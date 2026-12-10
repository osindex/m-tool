package studio

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	DefaultImageModel = "gpt-image-2.6"

	LayerRoleBase      = "base"
	LayerRoleProp      = "prop"
	LayerRoleElement   = "element"
	LayerRoleReference = "reference"

	BackgroundOpaque      = "opaque"
	BackgroundTransparent = "transparent"
)

// LayerItem represents one reference/base image layer in the Image Studio.
type LayerItem struct {
	ID          string `json:"id"`
	Path        string `json:"path"`
	Name        string `json:"name"`
	Role        string `json:"role"` // base | prop | element | reference
	Description string `json:"description,omitempty"`
	Enabled     bool   `json:"enabled"`
	SHA256      string `json:"sha256,omitempty"`
}

// CarouselPreset defines safe-zone banner sizes.
type CarouselPreset struct {
	Key   string
	Label string
	ReqW  int
	ReqH  int
	OutW  int
	OutH  int
}

var CarouselPresets = []CarouselPreset{
	{Key: "carousel-390", Label: "小轮播 390×200", ReqW: 400, ReqH: 208, OutW: 390, OutH: 200},
	{Key: "carousel-750", Label: "社区轮播 750×400", ReqW: 752, ReqH: 400, OutW: 750, OutH: 400},
	{Key: "carousel-780", Label: "二倍小轮播 780×400", ReqW: 784, ReqH: 400, OutW: 780, OutH: 400},
	{Key: "carousel-1920", Label: "官网横幅 1920×620", ReqW: 1920, ReqH: 640, OutW: 1920, OutH: 620},
	{Key: "carousel", Label: "超清横幅 3840×1240", ReqW: 3840, ReqH: 1280, OutW: 3840, OutH: 1240},
}

var gptImageVerRe = regexp.MustCompile(`(?i)gpt-image-(\d{1,2})(?:[.-](\d))?(?:[^0-9]|$)`)

// IsImageFile reports whether path has a supported image file extension.
func IsImageFile(path string) bool {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(path))) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp":
		return true
	default:
		return false
	}
}

// MIMEForPath returns the image MIME content type for a file path.
func MIMEForPath(path string) string {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(path))) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".bmp":
		return "image/bmp"
	default:
		return "image/png"
	}
}

// IsImageOnlyModel reports whether a model ID is an image-generation model.
func IsImageOnlyModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	for _, p := range []string{"gpt-image", "dall-e", "flux", "imagen", "ideogram", "sdxl", "stable-diffusion", "midjourney"} {
		if strings.Contains(m, p) {
			return true
		}
	}
	return false
}

// SplitChatAndImageModels partitions /v1/models IDs into chat models and image models.
func SplitChatAndImageModels(models []string) (chatModels, imageModels []string) {
	for _, m := range models {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		if IsImageOnlyModel(m) {
			imageModels = append(imageModels, m)
		} else {
			chatModels = append(chatModels, m)
		}
	}
	return chatModels, imageModels
}

// ParseGptImageVersion extracts major.minor version from gpt-image-* model names.
func ParseGptImageVersion(model string) (float64, bool) {
	m := gptImageVerRe.FindStringSubmatch(model)
	if len(m) < 2 {
		return 0, false
	}
	s := m[1]
	if len(m) >= 3 && m[2] != "" {
		s += "." + m[2]
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// IsFlexibleGptImageModel reports whether the model supports gpt-image-2.5+ flexible sizes & xhigh/max quality.
func IsFlexibleGptImageModel(model string) bool {
	v, ok := ParseGptImageVersion(model)
	return ok && v >= 2.5
}

// ResolveSupportedQuality gracefully downgrades xhigh/max to high on older image models.
func ResolveSupportedQuality(quality string, flexible bool) string {
	q := strings.ToLower(strings.TrimSpace(quality))
	if q == "" {
		return "high"
	}
	if !flexible && (q == "xhigh" || q == "max") {
		return "high"
	}
	return q
}

// ValidateCustomSize checks custom pixel bounds per gpt-image-2.5+ rules.
func ValidateCustomSize(width, height int, flexible bool) error {
	if width <= 0 || height <= 0 {
		return fmt.Errorf("自定义宽高必须为正整数")
	}
	if width%16 != 0 || height%16 != 0 {
		return fmt.Errorf("宽高必须是 16 的倍数")
	}
	if width > 3840 || height > 3840 {
		return fmt.Errorf("最长边不能超过 3840 像素")
	}
	ratio := math.Max(float64(width)/float64(height), float64(height)/float64(width))
	if ratio > 3.0 {
		return fmt.Errorf("长宽比不能超过 3:1")
	}
	if flexible {
		pixels := width * height
		if pixels < 655360 || pixels > 8294400 {
			return fmt.Errorf("总像素必须在 655,360 ～ 8,294,400 之间（当前 %d）", pixels)
		}
	} else if width < 256 || height < 256 {
		return fmt.Errorf("宽高不能小于 256 像素")
	}
	return nil
}

// EnlargeTo25Floor scales smaller aspect targets up to satisfy gpt-image-2.5's 655,360 px floor.
func EnlargeTo25Floor(width, height int) (int, int) {
	const (
		minPixels = 655360
		maxSide   = 3840
		step      = 16
	)
	if width*height >= minPixels {
		return width, height
	}
	targetRatio := float64(width) / float64(height)
	bestW, bestH := 1024, 1024
	bestDev := math.Inf(1)
	bestArea := math.MaxInt

	consider := func(cw, ch int) {
		if ch < step || ch > maxSide || cw < step || cw > maxSide || cw*ch < minPixels {
			return
		}
		dev := math.Abs(float64(cw)/float64(ch) - targetRatio)
		area := cw * ch
		if dev < bestDev-1e-9 || (math.Abs(dev-bestDev) <= 1e-9 && area < bestArea) {
			bestDev = dev
			bestArea = area
			bestW, bestH = cw, ch
		}
	}
	for wm := 1; wm <= maxSide/step; wm++ {
		cw := wm * step
		idealH := float64(cw) / targetRatio
		floorH := int(math.Max(step, math.Ceil(float64(minPixels)/float64(cw)/step)*step))
		consider(cw, min(maxSide, floorH))
		consider(cw, min(maxSide, int(math.Ceil(idealH/step))*step))
		consider(cw, min(maxSide, int(math.Floor(idealH/step))*step))
	}
	return bestW, bestH
}

// ResolveRequestSize computes the final size string passed to /v1/images/*.
func ResolveRequestSize(sizeMode, presetSize string, customW, customH int, model string) (string, error) {
	flexible := IsFlexibleGptImageModel(model)
	switch sizeMode {
	case "", "auto":
		return "auto", nil
	case "preset":
		if strings.TrimSpace(presetSize) == "" {
			return "1024x1024", nil
		}
		return strings.TrimSpace(presetSize), nil
	case "custom":
		if err := ValidateCustomSize(customW, customH, flexible); err != nil {
			return "", err
		}
		return fmt.Sprintf("%dx%d", customW, customH), nil
	default:
		for _, p := range CarouselPresets {
			if p.Key == sizeMode {
				rw, rh := p.ReqW, p.ReqH
				if flexible {
					rw, rh = EnlargeTo25Floor(rw, rh)
				}
				return fmt.Sprintf("%dx%d", rw, rh), nil
			}
		}
		return "1024x1024", nil
	}
}

// LayerRoleLabel returns a readable Chinese label for a layer role.
func LayerRoleLabel(role string) string {
	switch role {
	case LayerRoleBase:
		return "底图"
	case LayerRoleProp:
		return "道具"
	case LayerRoleElement:
		return "元素"
	default:
		return "参考"
	}
}

// ComposeFinalPrompt combines prompt, scene, enabled reference layers, carousel safe-zone, and transparency constraints.
func ComposeFinalPrompt(prompt, scene string, layers []LayerItem, sizeMode, bgMode string) string {
	var parts []string
	if p := strings.TrimSpace(prompt); p != "" {
		parts = append(parts, p)
	}
	if sc := strings.TrimSpace(scene); sc != "" {
		parts = append(parts, "使用场景："+sc)
	}
	var layerLines []string
	idx := 0
	for _, l := range layers {
		if !l.Enabled || strings.TrimSpace(l.Path) == "" {
			continue
		}
		idx++
		line := fmt.Sprintf("图%d（%s·%s）", idx, LayerRoleLabel(l.Role), l.Name)
		if desc := strings.TrimSpace(l.Description); desc != "" {
			line += "：" + desc
		}
		layerLines = append(layerLines, line)
	}
	if len(layerLines) > 0 {
		parts = append(parts, "参考图层说明：\n"+strings.Join(layerLines, "\n"))
	}
	if strings.HasPrefix(sizeMode, "carousel") {
		parts = append(parts, "版式要求：重要人物、文字、Logo 和按钮不得贴近边缘，四周至少保留 3% 安全区域。")
	}
	if bgMode == BackgroundTransparent {
		parts = append(parts, "背景要求：纯透明 Alpha 通道背景（禁止白底或棋盘格伪透明）。")
	}
	return strings.Join(parts, "\n\n")
}

// HashFileSHA256 computes a hex SHA-256 digest of a file for layer deduplication.
func HashFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
