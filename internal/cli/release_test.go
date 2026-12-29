package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fireflycore/go-control-contract/routing"
)

func TestReleaseRoleAndRequiredDecisions(t *testing.T) {
	root := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("X-Consul-Token") != "reader" || r.URL.RawQuery != "consistent" {
			t.Error("unexpected operation", r.Method, r.URL)
		}
		w.WriteHeader(404)
	}))
	defer server.Close()
	t.Setenv("FIREFLY_ROUTING_READ_TOKEN", "reader")
	t.Setenv("FIREFLY_ROUTING_STAGE_TOKEN", "stage")
	t.Setenv("FIREFLY_ROUTING_ACTIVATE_TOKEN", "")
	t.Setenv("CONSUL_HTTP_TOKEN", "unrelated")
	run := func(ok bool, args ...string) string {
		t.Helper()
		var out bytes.Buffer
		err := Execute(t.Context(), Runtime{
			WorkDir: root,
			Out:     &out,
			Err:     &out,
		}, append([]string{"release", "--env", "dev", "--cluster", "a", "--namespace", "demo"}, args...))
		if (err == nil) != ok {
			t.Fatal(args, err, out.String())
		}
		return strings.TrimSpace(out.String())
	}
	d := run(true, "build", "--empty")
	if len(d) != 64 || !strings.Contains(run(true, "validate", "--digest", d), `"services":[]`) || run(true, "diff", "--digest", d) != "[]" {
		t.Fatal(d)
	}
	if !strings.Contains(run(true, "status", "--consul", server.URL), `"generation":0`) {
		t.Fatal("bad initial status")
	}
	// 无当前角色令牌时，不能借用其他角色或 Consul 的通用令牌。
	key := "firefly/routing/v2/dev/a/demo/releases/" + d
	raw, err := os.ReadFile(filepath.Join(root, "routing", "releases", d))
	if err != nil {
		t.Fatal(err)
	}
	anonymous := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Values("X-Consul-Token") != nil {
			t.Error("unexpected token header")
		}
		switch r.URL.Path {
		case "/v1/kv/" + key:
			if r.Method == http.MethodPut && r.URL.RawQuery == "cas=0" {
				body, err := io.ReadAll(r.Body)
				if err != nil || !bytes.Equal(body, raw) {
					t.Error("unexpected release body", err)
				}
				_, _ = w.Write([]byte("true"))
				return
			}
			if r.Method != http.MethodGet || r.URL.RawQuery != "consistent" {
				t.Error("unexpected release operation", r.Method, r.URL)
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{"Key": key, "ModifyIndex": 1, "Value": raw}})
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer anonymous.Close()
	t.Setenv("FIREFLY_ROUTING_STAGE_TOKEN", "")
	if got := run(true, "stage", "--consul", anonymous.URL, "--digest", d); got != d {
		t.Fatal(got)
	}
	t.Setenv("FIREFLY_ROUTING_READ_TOKEN", "  ")
	t.Setenv("FIREFLY_ROUTING_STAGE_TOKEN", "stage")
	if got := run(false, "status", "--consul", anonymous.URL); !strings.Contains(got, "HTTP 403") {
		t.Fatal(got)
	}
	for _, tc := range []struct {
		action string
		want   string
		args   []string
	}{
		{
			action: "activate",
			want:   "--expect-index",
			args:   nil,
		},
		{
			action: "rollback",
			want:   "--to-generation",
			args:   []string{"--expect-index", "1", "--expect-generation", "1"},
		},
		{
			action: "activate",
			want:   "require --sidecar-config and --gateway-config",
			args:   []string{"--expect-index", "0", "--expect-generation", "0"},
		},
	} {
		if text := run(false, append([]string{tc.action, "--consul", server.URL, "--digest", d, "--empty"}, tc.args...)...); !strings.Contains(text, tc.want) {
			t.Fatal(text)
		}
	}
}

// 发布只读取逻辑身份，不读取业务构建文件或泄露凭据。
func TestReleaseBuildFromBootstrap(t *testing.T) {
	root := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(ok bool, env string, args ...string) string {
		t.Helper()
		var out bytes.Buffer
		err := Execute(t.Context(), Runtime{
			WorkDir: root,
			Out:     &out,
			Err:     &out,
		}, append([]string{"release", "--env", env, "--cluster", "a", "--namespace", "demo"}, args...))
		if (err == nil) != ok || strings.Contains(out.String(), "private-value") {
			t.Fatal(args, err, out.String())
		}
		return strings.TrimSpace(out.String())
	}
	const config = `{"app":{"id":"app","env":"dev","secret":"private-value"},"service":{"name":"orders","namespace":"demo","type":"svc","cluster_domain":"cluster.local","port":9090},"server_port":10100}`
	const pair = "bootstrap.json"
	write("bootstrap.json", config)
	for _, bad := range []string{
		"capability.json",
		"bootstrap.json=",
		"=capability.json",
		"missing=capability.json",
		"bootstrap.json=missing",
	} {
		run(false, "dev", "build", "--service", bad)
	}
	for _, bad := range []string{
		strings.Replace(config, "demo", "other", 1),
		strings.Replace(config, "dev", "prod", 1),
		strings.Replace(config, "9090", "65536", 1),
		strings.Replace(config, "cluster.local", "", 1),
		strings.Replace(config, "9090", "0", 1),
	} {
		write("bootstrap.json", bad)
		run(false, "dev", "build", "--service", pair)
	}
	var previous string
	for _, env := range []string{"dev", "prod"} {
		cfg := strings.Replace(config, "dev", env, 1)
		cfg = strings.Replace(cfg, "cluster.local", env+".local", 1)
		write("bootstrap.json", cfg)
		digest := run(true, env, "build", "--service", pair)
		var r routing.Release
		if err := json.Unmarshal([]byte(run(true, env, "validate", "--digest", digest)), &r); err != nil || len(r.Services) != 1 {
			t.Fatal(r, err)
		}
		a := r.Services[0]
		if a.Binding.DNS != "orders.demo.svc."+env+".local" || a.Binding.Port != 9090 || a.Digest == previous || a.Digest != a.Binding.Digest() {
			t.Fatal(a)
		}
		raw, err := os.ReadFile(filepath.Join(root, "routing", "bindings", a.Digest))
		if err != nil || bytes.Contains(raw, []byte("private-value")) || routing.Digest(raw) != a.Digest {
			t.Fatal("invalid published binding", err)
		}
		previous = a.Digest
		write("bootstrap.json", strings.Replace(cfg, "10100", "20200", 1))
		if got := run(true, env, "build", "--service", pair); got != digest {
			t.Fatal("listener changed logical identity")
		}
	}
}
