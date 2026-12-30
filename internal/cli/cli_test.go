package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fireflycore/cli/internal/project"
)

func TestProjectInitTypeProtoWritesProtoProject(t *testing.T) {
	root := t.TempDir()
	var out bytes.Buffer
	runtime := Runtime{
		WorkDir:  root,
		CacheDir: t.TempDir(),
		Out:      &out,
		Err:      &out,
	}

	err := Execute(context.Background(), runtime, []string{
		"project", "init",
		"--type", "proto",
		"--namespace", "lhdht",
		"--proto-repo", "lhdht/backend/proto",
		"--proto-module", "buf.build/lhdht/grpc",
		"--proto-version", "v0.0.1",
	})
	if err != nil {
		t.Fatal(err)
	}

	cfg, _, err := project.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Project.Type != project.ProjectTypeProto {
		t.Fatalf("project.type = %s, want %s", cfg.Project.Type, project.ProjectTypeProto)
	}
	if cfg.Proto.Namespace != "lhdht" {
		t.Fatalf("proto.namespace = %s", cfg.Proto.Namespace)
	}
	if cfg.Proto.Repo != "lhdht/backend/proto" {
		t.Fatalf("proto.repo = %s", cfg.Proto.Repo)
	}
	resolved, err := cfg.Resolve(root, project.ConfigPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if resolved.ObjectKey != "lhdht/v0.0.1.pb" {
		t.Fatalf("descriptor key = %s", resolved.ObjectKey)
	}
}

func TestProjectInitRejectsProtoRepoTypeWithProtoHint(t *testing.T) {
	root := t.TempDir()
	var out bytes.Buffer
	runtime := Runtime{
		WorkDir:  root,
		CacheDir: t.TempDir(),
		Out:      &out,
		Err:      &out,
	}

	err := Execute(context.Background(), runtime, []string{
		"project", "init",
		"--type", "proto_repo",
	})
	if err == nil {
		t.Fatal("project init succeeded, want unsupported project type error")
	}
	if !strings.Contains(err.Error(), `use "proto"`) {
		t.Fatalf("error = %q, want proto hint", err.Error())
	}
}

func TestProjectInfoTypeProtoUsesVersionedLabels(t *testing.T) {
	root := t.TempDir()
	runtime := Runtime{
		WorkDir:  root,
		CacheDir: t.TempDir(),
		Out:      &bytes.Buffer{},
		Err:      &bytes.Buffer{},
	}

	err := Execute(context.Background(), runtime, []string{
		"project", "init",
		"--type", "proto",
		"--namespace", "lhdht",
		"--proto-repo", "lhdht/backend/proto",
		"--proto-module", "buf.build/lhdht/grpc",
		"--proto-version", "v0.0.1",
	})
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	runtime.Out = &out
	err = Execute(context.Background(), runtime, []string{"project", "info"})
	if err != nil {
		t.Fatal(err)
	}

	text := out.String()
	if !strings.Contains(text, "descriptor.versioned_ref: s3://descriptor/lhdht/v0.0.1.pb") {
		t.Fatalf("project info missing versioned ref label:\n%s", text)
	}
	legacyLabel := "\ndescriptor" + "_ref:"
	if strings.Contains(text, legacyLabel) {
		t.Fatalf("proto project info must not use legacy descriptor label:\n%s", text)
	}
	if strings.Contains(text, "current") {
		t.Fatalf("project info still has current ref:\n%s", text)
	}
}

func TestProjectInfoTypeServiceDoesNotShowDescriptorPublishingFields(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "conf"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module github.com/fireflycore/app\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "conf", "bootstrap.json"), []byte(`{"app":{"version":"v1.2.3"}}`), 0644); err != nil {
		t.Fatal(err)
	}

	runtime := Runtime{
		WorkDir:  root,
		CacheDir: t.TempDir(),
		Out:      &bytes.Buffer{},
		Err:      &bytes.Buffer{},
	}
	err := Execute(context.Background(), runtime, []string{
		"project", "init",
		"--service", "app",
		"--app-id", "app",
		"--module", "github.com/fireflycore/app",
		"--s3-endpoint", "https://minio.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	runtime.Out = &out
	err = Execute(context.Background(), runtime, []string{"project", "info"})
	if err != nil {
		t.Fatal(err)
	}

	text := out.String()
	if !strings.Contains(text, "version: v1.2.3") {
		t.Fatalf("project info missing service version:\n%s", text)
	}
	for _, disallowed := range []string{
		"descriptor.file:",
		"descriptor.object_key:",
		"descriptor.versioned_ref:",
		"descriptor" + "_ref:",
	} {
		if strings.Contains(text, disallowed) {
			t.Fatalf("service project info must not show %s\n%s", disallowed, text)
		}
	}
	configBytes, err := os.ReadFile(filepath.Join(root, ".firefly", "project.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	configText := string(configBytes)
	for _, disallowed := range []string{"\ndescriptor:", "\ns3:"} {
		if strings.Contains(configText, disallowed) {
			t.Fatalf("service project config must not contain %s\n%s", disallowed, configText)
		}
	}
}

func TestDescriptorPushTypeProtoUsesVersionedLabels(t *testing.T) {
	t.Setenv("FIREFLY_S3_BUCKET", "")
	root := t.TempDir()
	var out bytes.Buffer
	runtime := Runtime{
		WorkDir:  root,
		CacheDir: t.TempDir(),
		Out:      &out,
		Err:      &out,
	}

	err := Execute(context.Background(), runtime, []string{
		"project", "init",
		"--type", "proto",
		"--namespace", "lhdht",
		"--proto-repo", "lhdht/backend/proto",
		"--proto-module", "buf.build/lhdht/grpc",
		"--proto-version", "v0.0.1",
	})
	if err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if err = Execute(t.Context(), runtime, []string{"descriptor", "build", "--buf", fakeBuf(t, root)}); err != nil {
		t.Fatal(err)
	}
	err = Execute(t.Context(), runtime, []string{"descriptor", "push", "--dry-run"})
	if err != nil {
		t.Fatal(err)
	}

	text := out.String()
	if !strings.Contains(text, "descriptor.versioned_ref: s3://descriptor/lhdht/v0.0.1.pb") {
		t.Fatalf("push output missing versioned ref label:\n%s", text)
	}
	legacyVersionedLabel := "\ndescriptor" + "_ref:"
	legacyCurrentLabel := "\ncurrent_descriptor" + "_ref:"
	if strings.Contains(text, legacyVersionedLabel) || strings.Contains(text, legacyCurrentLabel) {
		t.Fatalf("push output must not use legacy descriptor labels:\n%s", text)
	}
	if strings.Contains(text, "current") {
		t.Fatalf("push output still has current ref label:\n%s", text)
	}
}

func fakeBuf(t *testing.T, root string) string {
	t.Helper()
	path := filepath.Join(root, "fake-buf.sh")
	script := "#!/bin/sh\nout=\"\"\nwhile [ \"$#\" -gt 0 ]; do\n  if [ \"$1\" = \"-o\" ]; then\n    shift\n    out=\"$1\"\n  fi\n  shift\ndone\nmkdir -p \"$(dirname \"$out\")\"\nprintf 'fake descriptor' > \"$out\"\n"
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDescriptorRejectsCustomRouting(t *testing.T) {
	for _, args := range [][]string{{"descriptor", "publish", "--routing-config", "bad"}, {"descriptor", "push", "--current-key", "other"}} {
		var out bytes.Buffer
		if err := Execute(t.Context(), Runtime{
			WorkDir: t.TempDir(),
			Out:     &out,
			Err:     &out,
		}, args); err == nil {
			t.Fatal("obsolete command accepted", args)
		}
	}
}

// 验证命令行默认值不会覆盖启动文件中的项目身份。
func TestProjectCommandsUseBootstrapIdentity(t *testing.T) {
	root := filepath.Join(t.TempDir(), "sample")
	if err := os.MkdirAll(filepath.Join(root, "conf"), 0755); err != nil {
		t.Fatal(err)
	}
	raw := `{"service":{"name":"orders","namespace":"default"},"app":{"id":"orders-app","version":"v1.0.0","secret":"private-value"}}`
	if err := os.WriteFile(filepath.Join(root, project.DefaultBootstrapFile), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	runtime := Runtime{WorkDir: root, CacheDir: t.TempDir(), Out: &out, Err: &out}
	run := func(wantErr bool, args ...string) string {
		t.Helper()
		out.Reset()
		err := Execute(context.Background(), runtime, append([]string{"project"}, args...))
		if (err != nil) != wantErr || strings.Contains(out.String(), "private-value") {
			t.Fatalf("unexpected result for %v, err = %v", args, err)
		}
		return out.String()
	}
	run(false, "init")
	info := run(false, "info")
	for _, line := range []string{"service: orders\n", "app_id: orders-app\n", "namespace: default\n", "version: v1.0.0\n"} {
		if !strings.Contains(info, line) {
			t.Fatalf("missing %q in %s", line, info)
		}
	}
	run(false, "check")
	run(false, "init", "--namespace", "demo", "--overwrite")
	for _, text := range []string{run(false, "info"), run(true, "check")} {
		if !strings.Contains(text, "[failed] service.namespace:") || strings.Contains(text, "[failed] app.id:") || strings.Contains(text, "[failed] service.name:") {
			t.Fatal(text)
		}
	}
	run(false, "init", "--version-path", "app", "--overwrite")
	if !strings.Contains(run(false, "info"), "version_error:") {
		t.Fatal("expected invalid version path")
	}
	run(true, "check")
}
