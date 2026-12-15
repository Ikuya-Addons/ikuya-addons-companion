package spicetifycli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func useInsecure(t *testing.T) {
	t.Helper()
	allowInsecure = true
	t.Cleanup(func() { allowInsecure = false })
}

const goodDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func releaseServer(t *testing.T, body string, seen *http.Request) *Client {
	t.Helper()
	useInsecure(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen != nil {
			*seen = *r
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &Client{BaseURL: srv.URL}
}

func TestLatest(t *testing.T) {
	var seen http.Request
	c := releaseServer(t, `{"tag_name":"v2.46.7","draft":false,"prerelease":false,"assets":[
		{"name":"spicetify-2.46.7-windows-x64.zip","size":123,"browser_download_url":"https://github.com/spicetify/cli/releases/download/v2.46.7/spicetify-2.46.7-windows-x64.zip","digest":"`+goodDigest+`"},
		{"name":"nodigest.zip","size":5,"browser_download_url":"https://github.com/x","digest":null},
		{"name":"baddigest.zip","size":5,"browser_download_url":"https://github.com/y","digest":"md5:abc"}]}`, &seen)
	rel, err := c.Latest(context.Background(), "spicetify/cli")
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version != "2.46.7" || len(rel.Assets) != 3 {
		t.Fatalf("got %+v", rel)
	}
	a := rel.Assets[0]
	if a.Name != "spicetify-2.46.7-windows-x64.zip" || a.Size != 123 || a.SHA256 != strings.TrimPrefix(goodDigest, "sha256:") || !strings.HasPrefix(a.URL, "https://github.com/spicetify/cli/") {
		t.Fatalf("asset %+v", a)
	}
	if rel.Assets[1].SHA256 != "" || rel.Assets[2].SHA256 != "" {
		t.Fatalf("missing or malformed digests must read as empty: %+v", rel.Assets[1:])
	}
	if seen.URL.Path != "/repos/spicetify/cli/releases/latest" || seen.URL.RawQuery != "" {
		t.Fatalf("path %q", seen.URL.String())
	}
	if seen.Header.Get("User-Agent") != "WoWify-companion" || seen.Header.Get("Cookie") != "" || seen.Header.Get("Authorization") != "" {
		t.Fatalf("headers %v", seen.Header)
	}
}

func TestLatestRefusals(t *testing.T) {
	ok := `{"tag_name":"v1.2.3","assets":[]}`
	cases := []struct{ name, repo, body string }{
		{"other repo", "evil/cli", ok},
		{"path trick", "spicetify/cli/../../x", ok},
		{"empty repo", "", ok},
		{"draft", "spicetify/cli", `{"tag_name":"v1.2.3","draft":true}`},
		{"prerelease", "spicetify/cli", `{"tag_name":"v1.2.3","prerelease":true}`},
		{"tag without v", "spicetify/cli", `{"tag_name":"1.2.3"}`},
		{"tag with suffix", "spicetify/cli", `{"tag_name":"v1.2.3-beta"}`},
		{"tag two numbers", "spicetify/cli", `{"tag_name":"v1.2"}`},
		{"not json", "spicetify/cli", `<html>`},
		{"too large", "spicetify/cli", `{"tag_name":"v1.2.3","x":"` + strings.Repeat("a", maxReleaseJSON) + `"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := releaseServer(t, tc.body, nil)
			if _, err := c.Latest(context.Background(), tc.repo); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestLatestStatusAndMarketplace(t *testing.T) {
	useInsecure(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/spicetify/marketplace/releases/latest" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"tag_name":"v1.0.9","assets":[]}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL}
	rel, err := c.Latest(context.Background(), "spicetify/marketplace")
	if err != nil || rel.Version != "1.0.9" {
		t.Fatalf("%+v %v", rel, err)
	}
	if _, err := c.Latest(context.Background(), "spicetify/cli"); err == nil {
		t.Fatal("a 404 must be an error")
	}
}

func TestLatestRefusesPlainHTTPBase(t *testing.T) {
	c := &Client{BaseURL: "http://api.github.com"}
	if _, err := c.Latest(context.Background(), "spicetify/cli"); err == nil {
		t.Fatal("expected an error for a non-HTTPS base")
	}
}

func TestCLIAssetName(t *testing.T) {
	for goarch, want := range map[string]string{
		"amd64": "spicetify-2.46.7-windows-x64.zip",
		"arm64": "spicetify-2.46.7-windows-arm64.zip",
		"386":   "spicetify-2.46.7-windows-x32.zip",
	} {
		if got := CLIAssetName("2.46.7", goarch); got != want {
			t.Errorf("%s: got %q", goarch, got)
		}
	}
	if got := CLIAssetName("2.46.7", "riscv64"); got != "" {
		t.Errorf("unknown arch: got %q", got)
	}
}

func TestMachineArch(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	cases := []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"PROCESSOR_ARCHITEW6432": "ARM64", "PROCESSOR_ARCHITECTURE": "x86"}, "arm64"},
		{map[string]string{"PROCESSOR_ARCHITEW6432": "AMD64", "PROCESSOR_ARCHITECTURE": "x86"}, "amd64"},
		{map[string]string{"PROCESSOR_ARCHITECTURE": "AMD64"}, "amd64"},
		{map[string]string{"PROCESSOR_ARCHITECTURE": "ARM64"}, "arm64"},
		{map[string]string{"PROCESSOR_ARCHITECTURE": "x86"}, "386"},
		{map[string]string{"PROCESSOR_ARCHITECTURE": "IA64"}, runtimeArch},
		{nil, runtimeArch},
	}
	for _, c := range cases {
		if got := machineArch(env(c.env)); got != c.want {
			t.Errorf("%v: got %q, want %q", c.env, got, c.want)
		}
	}
	if MachineArch() == "" {
		t.Error("MachineArch is empty")
	}
}

func TestNewer(t *testing.T) {
	cases := []struct {
		latest, have string
		want         bool
	}{
		{"2.46.7", "2.46.6", true},
		{"2.46.7", "2.46.7", false},
		{"2.46.7", "2.47.0", false},
		{"2.10.0", "2.9.9", true},
		{"3.0.0", "2.99.99", true},
		{"v2.46.7", "2.46.6", true},
		{"2.46", "2.46.6", false},
		{"x.y.z", "1.0.0", false},
		{"2.46.7", "", false},
		{"2.46.7", "2.46.7-beta", false},
	}
	for _, c := range cases {
		if got := Newer(c.latest, c.have); got != c.want {
			t.Errorf("Newer(%q,%q) = %v", c.latest, c.have, got)
		}
	}
}
