package proxy

import (
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestParseAndSanitizeDomainRules(t *testing.T) {
	raw := `
# Custom direct domains
https://EXAMPLE.com/login?next=/
https://dev:password@example.net/dashboard
*.app.example.com, .api.example.com; example.com:443
203.0.113.10，[2001:db8::1]；sub.example.org # inline comment
-flag.example.com
bad-.example.com
evil.com';alert(1)//
bad"quote.com
a:b:c
nonnum:port
space_ok.internal
`
	got := ParseDomainRules(raw)
	want := []string{"example.com", "example.net", "app.example.com", "api.example.com", "203.0.113.10", "2001:db8::1", "sub.example.org", "space_ok.internal"}
	if !slices.Equal(got, want) {
		t.Fatalf("ParseDomainRules mismatch:\n got: %v\nwant: %v", got, want)
	}
	if FormatDomainRules(got) != strings.Join(want, "\n") {
		t.Fatalf("FormatDomainRules mismatch: %q", FormatDomainRules(got))
	}
}

func TestBuildNOProxyAndMatchesDirect(t *testing.T) {
	rules := RoutingRules{
		DirectDomains: []string{"*.example.com", "203.0.113.10", "[2001:db8::1]", "1.2", "localhost"},
	}.Normalize()

	noProxy := BuildNOProxy(rules.DirectDomains)
	want := "localhost,127.0.0.1,::1,example.com,.example.com,203.0.113.10,2001:db8::1,1.2,.1.2"
	if noProxy != want {
		t.Fatalf("BuildNOProxy mismatch:\n got: %q\nwant: %q", noProxy, want)
	}

	cases := map[string]bool{
		"example.com":      true,
		"www.example.com":  true,
		"a.b.example.com.": true,
		"notexample.com":   false,
		"google.com":       false,
		"203.0.113.10":     true,
		"[2001:db8::1]":    true,
		"2001:db8::2":      false,
		// IPv4 literal must NOT suffix-match domain rule "1.2"
		"203.0.1.2": false,
	}
	for host, expected := range cases {
		if got := rules.MatchesDirect(host); got != expected {
			t.Fatalf("MatchesDirect(%q) = %v, want %v", host, got, expected)
		}
	}
}

func TestBuildPACWithRulesAndLiveEvaluation(t *testing.T) {
	rules := RoutingRules{
		DirectDomains: []string{"example.com", "corp", "203.0.113.10", "1.2", "[2001:db8::1]"},
		ProxyDomains:  []string{"*.cn", "www.baidu.com"},
	}
	script := string(BuildPACWithRules("127.0.0.1:10809", rules))
	if !strings.Contains(script, `"example.com":1`) {
		t.Fatalf("expected custom direct domain example.com in PAC script")
	}
	if !strings.Contains(script, `"cn":1`) {
		t.Fatalf("expected custom TLD proxy rule cn in PAC script")
	}

	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Logf("node not found in PATH, skipping JS execution check")
		return
	}

	evalJS := script + `
const cases = [
  ["https://example.com/", "example.com", "DIRECT"],
  ["https://www.example.com/foo", "www.example.com", "DIRECT"],
  ["https://app.example.com/", "app.example.com.", "DIRECT"],
  ["https://notexample.com/", "notexample.com", "PROXY 127.0.0.1:10809"],
  ["https://intranet.corp/", "intranet.corp", "DIRECT"],
  ["https://10.example.net/", "10.example.net", "PROXY 127.0.0.1:10809"],
  ["https://www.google.com/", "www.google.com", "PROXY 127.0.0.1:10809"],
  ["https://ip.cn/", "ip.cn", "PROXY 127.0.0.1:10809"],
  ["https://sub.ip.cn/", "sub.ip.cn", "PROXY 127.0.0.1:10809"],
  ["https://www.baidu.com/", "www.baidu.com", "PROXY 127.0.0.1:10809"],
  ["https://tieba.baidu.com/", "tieba.baidu.com", "DIRECT"],
  ["https://www.qq.com/", "www.qq.com", "DIRECT"],
  ["http://203.0.113.10/", "203.0.113.10", "DIRECT"],
  ["http://203.0.1.2/", "203.0.1.2", "PROXY 127.0.0.1:10809"],
  ["http://[2001:db8::1]/", "[2001:db8::1]", "DIRECT"],
  ["http://[2606:4700:4700::1111]/", "[2606:4700:4700::1111]", "PROXY 127.0.0.1:10809"],
  ["http://[::1234]/", "[::1234]", "PROXY 127.0.0.1:10809"],
  ["http://[fe90::1]/", "[fe90::1]", "DIRECT"],
  ["http://[fe80::1]/", "[fe80::1]", "DIRECT"],
  ["http://[::1]/", "[::1]", "DIRECT"],
  ["http://192.168.1.10/", "192.168.1.10", "DIRECT"],
  ["http://localhost:8080/", "localhost", "DIRECT"],
];
for (const [u, h, want] of cases) {
  const got = FindProxyForURL(u, h);
  if (got !== want) {
    console.error("MISMATCH", h, "got=", got, "want=", want);
    process.exit(1);
  }
}
console.log("OK");
`
	cmd := exec.Command(nodePath)
	cmd.Stdin = strings.NewReader(evalJS)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("PAC JS evaluation failed: %v\noutput: %s", err, string(out))
	}
}

func TestPACServerHotUpdateCacheBuster(t *testing.T) {
	srv, err := StartPACServer("127.0.0.1:0", "127.0.0.1:10809")
	if err != nil {
		t.Fatalf("StartPACServer failed: %v", err)
	}
	defer srv.Close()

	u1 := srv.URL()
	if strings.Contains(u1, "?v=") {
		t.Fatalf("expected initial PAC URL without ?v=, got %q", u1)
	}

	resp1, err := http.Get(u1)
	if err != nil {
		t.Fatalf("GET initial PAC failed: %v", err)
	}
	body1, _ := io.ReadAll(resp1.Body)
	resp1.Body.Close()
	if strings.Contains(string(body1), `"example.com":1`) {
		t.Fatalf("initial PAC should not contain example.com")
	}
	if cc := resp1.Header.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("expected no-store Cache-Control header, got %q", cc)
	}

	srv.Update("127.0.0.1:10809", RoutingRules{DirectDomains: []string{"example.com"}})
	u2 := srv.URL()
	if !strings.HasSuffix(u2, "?v=2") {
		t.Fatalf("expected updated PAC URL ending with ?v=2, got %q", u2)
	}

	resp2, err := http.Get(u2)
	if err != nil {
		t.Fatalf("GET updated PAC failed: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if !strings.Contains(string(body2), `"example.com":1`) {
		t.Fatalf("updated PAC missing example.com: %s", fmt.Sprintf("%.200s", string(body2)))
	}
}
