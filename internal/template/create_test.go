package template

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCreateBindsModuleAndServiceSeparately(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "templates", "go-layout", "candidate")
	if err := os.MkdirAll(filepath.Join(dir, "conf"), 0755); err != nil {
		t.Fatal(err)
	}
	for name, source := range map[string]string{
		"go.mod":              "module go-layout\n",
		"service.go":          `import "go-layout/internal/server"`,
		"run.sh":              `project_name="go-layout"`,
		"conf/bootstrap.json": `{"sidecar_agent":{"capability_digest":""},"app":{"name":"go-layout"},"service":{"name":"go-layout","namespace":"demo","type":"svc","cluster_domain":"local","port":9091}}`,
		"buf.gen.yaml": `plugins:
  - remote: buf.build/grpc/go
    opt: paths=source_relative
  - local: protoc-gen-gateway-manifest
    strategy: all
    opt:
      - include_package_prefix=acme.demo.
    # 保留模板注释
managed:
  override:
    - file_option: go_package_prefix
      value: go-layout/dep/protobuf/gen
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0644); err != nil {
			t.Fatal(err)
		}
	}
	opts := CreateOptions{
		Root:            root,
		CacheDir:        root,
		Name:            "sample",
		TemplateVersion: "candidate",
		Module:          "example.org/go-layout/sample",
		Service:         "orders",
		AppId:           "orders-app",
	}
	result, err := Create(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	for k, values := range map[string][]string{
		"go.mod":              {"module " + opts.Module},
		"service.go":          {opts.Module + "/internal/server"},
		"run.sh":              {`project_name="sample"`},
		"conf/bootstrap.json": {`"id": "orders-app"`, `"name": "orders"`},
		"buf.gen.yaml":        {"# 保留模板注释", "include_package_prefix=acme.demo.", opts.Module + "/dep/protobuf/gen"},
	} {
		raw, err := os.ReadFile(filepath.Join(result.Path, k))
		if err != nil {
			t.Fatal(err)
		}
		if k == "buf.gen.yaml" {
			for _, key := range []string{"app_id=", "service_name=", "protocol=", "dns=", "logical_port="} {
				if strings.Contains(string(raw), key) {
					t.Fatal("unexpected deployment option", key)
				}
			}
		}
		for _, v := range values {
			if !strings.Contains(string(raw), v) {
				t.Fatalf("%s missing %q", k, v)
			}
		}
	}
}

func TestCapabilityTemplateContract(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "conf")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, path), []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
	}

	write("conf/bootstrap.json", `{"sidecar_agent":{}}`)
	write("buf.gen.yaml", "plugins: []")
	if err := checkCapabilityTemplate(root); err == nil || !strings.Contains(err.Error(), "capability_digest") {
		t.Fatalf("expected missing capability digest, got %v", err)
	}
	write("conf/bootstrap.json", `{"app":{"id":"orders-app"},"sidecar_agent":{"capability_digest":""},"service":{"name":"orders","namespace":"demo","type":"svc","cluster_domain":"local","port":9091}}`)
	write("buf.gen.yaml", "plugins: [{local: protoc-gen-gateway-manifest, strategy: all}]")
	if err := checkCapabilityTemplate(root); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"plugins: []",
		"plugins: [{local: protoc-gen-gateway-manifest, strategy: all}, {local: protoc-gen-gateway-manifest, strategy: all}]",
		"plugins: [{local: protoc-gen-gateway-manifest, strategy: all, opt: 'include_service=test,dns=old'}]",
		"plugins: [{local: protoc-gen-gateway-manifest, opt: [app_id=test]}]",
		"plugins: [{local: protoc-gen-gateway-manifest, strategy: all, opt: [app_id=x, app_id=y]}]",
		"plugins: [{local: protoc-gen-gateway-manifest, strategy: all, opt: [app_id=x]}]",
	} {
		write("buf.gen.yaml", bad)
		if err := checkCapabilityTemplate(root); err == nil {
			t.Fatal("invalid v2 template accepted")
		}
	}
}

func TestCreateRejectsOldTemplateWithoutLeavingProject(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "templates", "go-layout", "candidate")
	if err := os.MkdirAll(filepath.Join(dir, "conf"), 0755); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"go.mod":              "module go-layout\n",
		"conf/bootstrap.json": `{"sidecar_agent":{}}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, k), []byte(v), 0644); err != nil {
			t.Fatal(err)
		}
	}
	opts := CreateOptions{
		Root:            root,
		CacheDir:        root,
		Name:            "sample",
		TemplateVersion: "candidate",
		Module:          "demo.org/orders",
		Service:         "orders",
		AppId:           "orders-app",
	}
	if _, err := Create(t.Context(), opts); err == nil || !strings.Contains(err.Error(), "capability_digest") {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, opts.Name)); !os.IsNotExist(err) {
		t.Fatal("unexpected project", err)
	}
}
