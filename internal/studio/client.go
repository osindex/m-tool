package studio

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// GenerateRequest carries all parameters for /v1/images/generations or /v1/images/edits.
type GenerateRequest struct {
	Model          string      `json:"model"`
	Prompt         string      `json:"prompt"`
	Scene          string      `json:"scene,omitempty"`
	FinalOverride  string      `json:"final_override,omitempty"`
	SizeMode       string      `json:"size_mode"`
	PresetSize     string      `json:"preset_size,omitempty"`
	CustomWidth    int         `json:"custom_width,omitempty"`
	CustomHeight   int         `json:"custom_height,omitempty"`
	Quality        string      `json:"quality"`
	BackgroundMode string      `json:"background_mode"`
	OutputFormat   string      `json:"output_format"`
	Count          int         `json:"count"`
	Layers         []LayerItem `json:"layers,omitempty"`
}

// GeneratedImage describes one generated image saved on disk.
type GeneratedImage struct {
	Path      string    `json:"path"`
	Filename  string    `json:"filename"`
	Width     int       `json:"width"`
	Height    int       `json:"height"`
	SizeBytes int64     `json:"size_bytes"`
	CreatedAt time.Time `json:"created_at"`
}

// HistoryRecord persists one image studio generation run locally.
type HistoryRecord struct {
	ID             string           `json:"id"`
	Model          string           `json:"model"`
	Mode           string           `json:"mode"` // text | edit
	Prompt         string           `json:"prompt"`
	Scene          string           `json:"scene,omitempty"`
	FinalPrompt    string           `json:"final_prompt"`
	Size           string           `json:"size"`
	SizeMode       string           `json:"size_mode"`
	Quality        string           `json:"quality"`
	BackgroundMode string           `json:"background_mode"`
	OutputFormat   string           `json:"output_format"`
	Layers         []LayerItem      `json:"layers,omitempty"`
	Images         []GeneratedImage `json:"images"`
	CreatedAt      time.Time        `json:"created_at"`
}

// GenerateResult returns saved images plus resolved request metadata.
type GenerateResult struct {
	Images       []GeneratedImage
	FinalPrompt  string
	ResolvedSize string
	Mode         string // text | edit
	Model        string
}

// Generate calls /v1/images/generations (or /v1/images/edits when enabled layers exist)
// and saves the resulting image(s) into outDir. proxyFn optionally routes traffic via the local proxy.
func Generate(ctx context.Context, baseURL, apiKey, outDir string, req GenerateRequest, proxyFn func(*http.Request) (*url.URL, error)) (GenerateResult, error) {
	if strings.TrimSpace(apiKey) == "" && !strings.Contains(baseURL, "127.0.0.1") && !strings.Contains(baseURL, "localhost") {
		return GenerateResult{}, fmt.Errorf("未配置 API Key，请先前往「大模型设置」填写")
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = DefaultImageModel
	}
	count := req.Count
	if count < 1 {
		count = 1
	}
	if count > 4 {
		count = 4
	}
	bgMode := req.BackgroundMode
	if bgMode != BackgroundTransparent {
		bgMode = BackgroundOpaque
	}
	outFmt := strings.ToLower(strings.TrimSpace(req.OutputFormat))
	if outFmt != "webp" && outFmt != "jpeg" {
		outFmt = "png"
	}
	if bgMode == BackgroundTransparent {
		outFmt = "png"
	}

	finalPrompt := strings.TrimSpace(req.FinalOverride)
	if finalPrompt == "" {
		finalPrompt = ComposeFinalPrompt(req.Prompt, req.Scene, req.Layers, req.SizeMode, bgMode)
	}
	if finalPrompt == "" {
		return GenerateResult{}, fmt.Errorf("请输入画面描述或编辑指令")
	}

	resolvedSize, err := ResolveRequestSize(req.SizeMode, req.PresetSize, req.CustomWidth, req.CustomHeight, model)
	if err != nil {
		return GenerateResult{}, err
	}
	quality := ResolveSupportedQuality(req.Quality, IsFlexibleGptImageModel(model))

	var enabledLayers []LayerItem
	for _, l := range req.Layers {
		if l.Enabled && strings.TrimSpace(l.Path) != "" {
			enabledLayers = append(enabledLayers, l)
		}
	}

	endpointBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if endpointBase == "" {
		endpointBase = "https://api.openai.com/v1"
	}
	if !strings.HasSuffix(endpointBase, "/v1") {
		endpointBase += "/v1"
	}

	var httpReq *http.Request
	mode := "text"
	if len(enabledLayers) == 0 {
		payload := map[string]any{
			"model":         model,
			"prompt":        finalPrompt,
			"size":          resolvedSize,
			"quality":       quality,
			"n":             count,
			"background":    bgMode,
			"output_format": outFmt,
		}
		raw, _ := json.Marshal(payload)
		httpReq, err = http.NewRequestWithContext(ctx, http.MethodPost, endpointBase+"/images/generations", bytes.NewReader(raw))
		if err != nil {
			return GenerateResult{}, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
	} else {
		mode = "edit"
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("model", model)
		_ = mw.WriteField("prompt", finalPrompt)
		_ = mw.WriteField("size", resolvedSize)
		_ = mw.WriteField("quality", quality)
		_ = mw.WriteField("n", fmt.Sprintf("%d", count))
		_ = mw.WriteField("background", bgMode)
		_ = mw.WriteField("output_format", outFmt)

		fieldName := "image"
		if len(enabledLayers) > 1 {
			fieldName = "image[]"
		}
		for _, l := range enabledLayers {
			data, rerr := os.ReadFile(l.Path)
			if rerr != nil {
				return GenerateResult{}, fmt.Errorf("读取参考图 %s 失败: %w", l.Name, rerr)
			}
			h := make(textproto.MIMEHeader)
			h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, fieldName, filepath.Base(l.Path)))
			h.Set("Content-Type", MIMEForPath(l.Path))
			part, perr := mw.CreatePart(h)
			if perr != nil {
				return GenerateResult{}, perr
			}
			if _, werr := part.Write(data); werr != nil {
				return GenerateResult{}, werr
			}
		}
		_ = mw.Close()

		httpReq, err = http.NewRequestWithContext(ctx, http.MethodPost, endpointBase+"/images/edits", &body)
		if err != nil {
			return GenerateResult{}, err
		}
		httpReq.Header.Set("Content-Type", mw.FormDataContentType())
	}

	if strings.TrimSpace(apiKey) != "" {
		httpReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(apiKey))
	}
	httpReq.Header.Set("Accept", "application/json")

	tr := http.DefaultTransport.(*http.Transport).Clone()
	if proxyFn != nil {
		tr.Proxy = proxyFn
	}
	client := &http.Client{Transport: tr, Timeout: 180 * time.Second}

	resp, err := client.Do(httpReq)
	if err != nil {
		return GenerateResult{}, err
	}
	defer resp.Body.Close()

	respRaw, err := io.ReadAll(io.LimitReader(resp.Body, 128*1024*1024))
	if err != nil {
		return GenerateResult{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return GenerateResult{}, fmt.Errorf("%s", extractCleanImageError(resp.StatusCode, respRaw))
	}

	var parsed struct {
		Data []struct {
			B64JSON string `json:"b64_json"`
			URL     string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(respRaw, &parsed); err != nil {
		return GenerateResult{}, fmt.Errorf("解析生图响应失败: %w", err)
	}
	if len(parsed.Data) == 0 {
		return GenerateResult{}, fmt.Errorf("模型未返回任何图片数据")
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return GenerateResult{}, err
	}
	ext := "." + outFmt
	if ext == ".jpeg" {
		ext = ".jpg"
	}
	stamp := time.Now().Format("20060102-150405")

	saved := make([]GeneratedImage, 0, len(parsed.Data))
	for i, item := range parsed.Data {
		var imgBytes []byte
		switch {
		case strings.TrimSpace(item.B64JSON) != "":
			imgBytes, err = base64.StdEncoding.DecodeString(strings.TrimSpace(item.B64JSON))
			if err != nil {
				return GenerateResult{}, fmt.Errorf("解码图片 Base64 失败: %w", err)
			}
		case strings.TrimSpace(item.URL) != "":
			dlReq, derr := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSpace(item.URL), nil)
			if derr != nil {
				return GenerateResult{}, derr
			}
			dlResp, derr := client.Do(dlReq)
			if derr != nil {
				return GenerateResult{}, fmt.Errorf("下载生成图片失败: %w", derr)
			}
			imgBytes, err = io.ReadAll(io.LimitReader(dlResp.Body, 50*1024*1024))
			_ = dlResp.Body.Close()
			if err != nil || dlResp.StatusCode < 200 || dlResp.StatusCode >= 300 {
				return GenerateResult{}, fmt.Errorf("下载生成图片失败 (HTTP %d)", dlResp.StatusCode)
			}
		default:
			continue
		}

		name := fmt.Sprintf("mcore-%s-%d%s", stamp, i+1, ext)
		fullPath := filepath.Join(outDir, name)
		if err := os.WriteFile(fullPath, imgBytes, 0o644); err != nil {
			return GenerateResult{}, err
		}
		var w, h int
		if cfg, _, decErr := image.DecodeConfig(bytes.NewReader(imgBytes)); decErr == nil {
			w, h = cfg.Width, cfg.Height
		}
		saved = append(saved, GeneratedImage{
			Path:      fullPath,
			Filename:  name,
			Width:     w,
			Height:    h,
			SizeBytes: int64(len(imgBytes)),
			CreatedAt: time.Now(),
		})
	}
	if len(saved) == 0 {
		return GenerateResult{}, fmt.Errorf("未收到有效图片文件")
	}
	return GenerateResult{
		Images:       saved,
		FinalPrompt:  finalPrompt,
		ResolvedSize: resolvedSize,
		Mode:         mode,
		Model:        model,
	}, nil
}

// LoadHistory reads persisted studio generation records from <homeDir>/studio/history.json.
func LoadHistory(homeDir string) []HistoryRecord {
	path := filepath.Join(homeDir, "studio", "history.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var list []HistoryRecord
	if json.Unmarshal(data, &list) != nil {
		return nil
	}
	return list
}

// AppendHistory prepends a record and persists up to 60 recent entries atomically.
func AppendHistory(homeDir string, rec HistoryRecord) ([]HistoryRecord, error) {
	list := LoadHistory(homeDir)
	next := append([]HistoryRecord{rec}, list...)
	if len(next) > 60 {
		next = next[:60]
	}
	dir := filepath.Join(homeDir, "studio")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return next, err
	}
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return next, err
	}
	path := filepath.Join(dir, "history.json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return next, err
	}
	return next, os.Rename(tmp, path)
}

func extractCleanImageError(status int, raw []byte) string {
	var env struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &env) == nil {
		if m := strings.TrimSpace(env.Error.Message); m != "" {
			return m
		}
		if m := strings.TrimSpace(env.Message); m != "" {
			return m
		}
	}
	return fmt.Sprintf("生图请求失败 (HTTP %d)", status)
}
