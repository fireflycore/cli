package cli

import (
	"bytes"
	"encoding/json"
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
			want:   "missing role token",
			args:   []string{"--expect-index", "0", "--expect-generation", "0"},
		},
	} {
		if text := run(false, append([]string{tc.action, "--consul", server.URL, "--digest", d, "--empty"}, tc.args...)...); !strings.Contains(text, tc.want) {
			t.Fatal(text)
		}
	}
}

// 同一个构建文件可供不同部署使用，服务身份只影响发布对象。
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
	const data = `{"version":2,"protocol":"grpc","endpoint_only":true,"methods":[],"http_routes":[]}`
	const config = `{"app":{"id":"app","env":"dev","secret":"private-value"},"service":{"name":"orders","namespace":"demo","type":"svc","cluster_domain":"cluster.local","port":9090},"server_port":10100}`
	const pair = "bootstrap.json=capability.json"
	write("capability.json", data)
	write("bootstrap.json", config)
	for _, bad := range []string{
		"capability.json",
		"bootstrap.json=",
		"=capability.json",
		"missing=capability.json",
		"bootstrap.json=missing",
	} {
		run(false, "dev", "build", "--capability", bad)
	}
	for _, bad := range []string{
		strings.Replace(config, "demo", "other", 1),
		strings.Replace(config, "dev", "prod", 1),
		strings.Replace(config, "9090", "65536", 1),
		strings.Replace(config, "cluster.local", "", 1),
		strings.Replace(config, "9090", "0", 1),
	} {
		write("bootstrap.json", bad)
		run(false, "dev", "build", "--capability", pair)
	}
	var previous string
	for _, env := range []string{"dev", "prod"} {
		cfg := strings.Replace(config, "dev", env, 1)
		cfg = strings.Replace(cfg, "cluster.local", env+".local", 1)
		write("bootstrap.json", cfg)
		digest := run(true, env, "build", "--capability", pair)
		var r routing.Release
		if err := json.Unmarshal([]byte(run(true, env, "validate", "--digest", digest)), &r); err != nil || len(r.Services) != 1 {
			t.Fatal(r, err)
		}
		a := r.Services[0]
		if a.Binding.DNS != "orders.demo.svc."+env+".local" || a.Binding.Port != 9090 || a.Digest == previous || a.Digest == routing.Digest([]byte(data)) {
			t.Fatal(a)
		}
		raw, err := os.ReadFile(filepath.Join(root, "routing", "capabilities", a.Digest))
		if err != nil || bytes.Contains(raw, []byte("private-value")) || routing.Digest(raw) != a.Digest {
			t.Fatal("invalid published capability", err)
		}
		previous = a.Digest
		write("bootstrap.json", strings.Replace(cfg, "10100", "20200", 1))
		if got := run(true, env, "build", "--capability", pair); got != digest {
			t.Fatal("listener changed logical identity")
		}
	}
}
