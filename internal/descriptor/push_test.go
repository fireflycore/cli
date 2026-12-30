package descriptor

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fireflycore/cli/internal/project"
)

func TestBuildProtoDescriptorWithFakeBuf(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "go.mod", "module github.com/lhdht/proto\n")
	saveProtoProject(t, root)
	buf := fakeBuf(t, root)

	result, err := Build(context.Background(), BuildOptions{
		Root: root,
		Buf:  buf,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Namespace != "lhdht" {
		t.Fatalf("namespace = %s", result.Namespace)
	}
	if result.Version != "v0.0.1" {
		t.Fatalf("version = %s", result.Version)
	}
	if result.File != filepath.Join(root, "dep", "protobuf", "gen", "lhdht", "v0.0.1.pb") {
		t.Fatalf("file = %s", result.File)
	}
	if data := readFile(t, result.File); string(data) != "fake descriptor" {
		t.Fatalf("descriptor = %q", data)
	}
	if result.SHA256 == "" || result.Size == 0 {
		t.Fatalf("digest not populated: sha=%s size=%d", result.SHA256, result.Size)
	}
}

func TestPushOnlyVersionedDescriptor(t *testing.T) {
	root := t.TempDir()
	saveProtoProject(t, root)
	writeFile(t, root, "d.pb", "descriptor")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(root, "config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(root, "credentials"))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/example/lhdht/v0.0.1.pb" {
			_, _ = w.Write([]byte("descriptor"))
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil || string(raw) != "descriptor" || r.Method != "PUT" || r.URL.Path != "/example/lhdht/v0.0.1.pb" || r.Header.Get("If-None-Match") != "*" || r.Header.Get("X-Amz-Checksum-Sha256") == "" {
			t.Error("unexpected upload", r.Method, r.URL.Path, err)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	opts := PushOptions{
		Root:            root,
		File:            "d.pb",
		Bucket:          "example",
		Endpoint:        server.URL,
		ForcePathStyle:  true,
		AccessKeyId:     "test",
		SecretAccessKey: "test",
	}
	result, err := Push(t.Context(), opts)
	if err != nil || result.VersionedRef != "s3://example/lhdht/v0.0.1.pb" || result.Size != 10 {
		t.Fatal(result, err)
	}
	t.Setenv("FIREFLY_S3_ENDPOINT", "http://127.0.0.1:1")
	if err = result.ReadBack(t.Context(), opts, filepath.Join(root, "again.pb")); err != nil {
		t.Fatal(err)
	}
	opts.Key = "lhdht/current.pb"
	if _, err = Push(t.Context(), opts); err == nil {
		t.Fatal("accepted mutable key")
	}
}

func TestPushRejectsServiceProject(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "go.mod", "module github.com/fireflycore/app\n")
	cfg, err := project.NewConfig(project.InitOptions{
		Root:        root,
		ServiceName: "app",
		Module:      "github.com/fireflycore/app",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = project.Save(root, cfg, false); err != nil {
		t.Fatal(err)
	}

	_, err = Push(context.Background(), PushOptions{
		Root:   root,
		DryRun: true,
	})
	if err == nil {
		t.Fatal("expected descriptor push to reject service project")
	}
	if !strings.Contains(err.Error(), "descriptor push requires project.type=proto") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func saveProtoProject(t *testing.T, root string) {
	t.Helper()
	cfg, err := project.NewConfig(project.InitOptions{
		Root:         root,
		ProjectType:  project.ProjectTypeProto,
		Namespace:    "lhdht",
		ProtoRepo:    "lhdht/backend/proto",
		ProtoModule:  "buf.build/lhdht/grpc",
		ProtoVersion: "v0.0.1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = project.Save(root, cfg, false); err != nil {
		t.Fatal(err)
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

func writeFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestPushReportsEffectiveBucketAndKey(t *testing.T) {
	root := t.TempDir()
	saveProtoProject(t, root)
	writeFile(t, root, "d.pb", "descriptor")
	for _, tt := range []struct {
		flag string
		env  string
		want string
	}{
		{
			flag: "",
			env:  "",
			want: "descriptor",
		},
		{
			flag: "",
			env:  "from-env",
			want: "from-env",
		},
		{
			flag: "explicit",
			env:  "from-env",
			want: "explicit",
		},
	} {
		t.Setenv("FIREFLY_S3_BUCKET", tt.env)
		result, err := Push(t.Context(), PushOptions{
			Root:   root,
			File:   "d.pb",
			DryRun: true,
			Bucket: tt.flag,
			Key:    "custom/v0.0.1.pb",
		})
		if err != nil || result.Bucket != tt.want || result.VersionedRef != "s3://"+tt.want+"/custom/v0.0.1.pb" {
			t.Fatal(result, err)
		}
	}
}
