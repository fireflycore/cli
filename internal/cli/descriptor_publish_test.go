package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/fireflycore/go-control-contract/routing"
	"google.golang.org/protobuf/proto"
	pb "google.golang.org/protobuf/types/descriptorpb"
)

func TestPublishOnlyProtocol(t *testing.T) {
	root := t.TempDir()
	runtime := Runtime{WorkDir: root, CacheDir: t.TempDir(), Out: io.Discard, Err: io.Discard}
	if err := Execute(t.Context(), runtime, []string{"project", "init", "--type", "proto", "--namespace", "demo", "--proto-repo", "demo/proto", "--proto-module", "buf.build/demo/grpc", "--proto-version", "v0.0.1"}); err != nil {
		t.Fatal(err)
	}
	msg := proto.String(".demo.Msg")
	set := &pb.FileDescriptorSet{File: []*pb.FileDescriptorProto{{Name: proto.String("demo.proto"), Package: proto.String("demo"), Syntax: proto.String("proto3"), MessageType: []*pb.DescriptorProto{{Name: proto.String("Msg")}}, Service: []*pb.ServiceDescriptorProto{{Name: proto.String("Test"), Method: []*pb.MethodDescriptorProto{{Name: proto.String("Read"), InputType: msg, OutputType: msg}}}}}}}
	raw, err := proto.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "demo.pb"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var obj, pointer []byte
	var uploads, writes int
	key := routing.DescriptorKey("demo")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/bucket/demo/v0.0.1.pb":
			if r.Method == "PUT" {
				uploads++
				obj, _ = io.ReadAll(r.Body)
				return
			}
			w.Write(obj)
		case "/v1/kv/" + key:
			if r.Method == "PUT" {
				if r.URL.Query().Get("cas") != "0" {
					t.Error("missing CAS")
				}
				writes++
				pointer, _ = io.ReadAll(r.Body)
				w.Write([]byte("true"))
				return
			}
			if pointer == nil {
				http.NotFound(w, r)
				return
			}
			json.NewEncoder(w).Encode([]any{map[string]any{"Key": key, "Value": pointer, "ModifyIndex": 7}})
		default:
			t.Error("unexpected external operation", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("CONSUL_HTTP_TOKEN", "")
	args := []string{"descriptor", "publish", "--file", "demo.pb", "--bucket", "bucket", "--force-path-style", "--access-key-id", "test", "--secret-access-key", "test", "--endpoint", srv.URL, "--consul", srv.URL}
	for _, extra := range [][]string{{"--dry-run"}, nil, {"--existing"}} {
		if err := Execute(t.Context(), runtime, append(args, extra...)); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	d, err := routing.ParseDescriptorCurrent(pointer, "demo")
	if uploads != 1 || writes != 1 || !bytes.Equal(obj, raw) || err != nil || d.SHA256 != routing.Digest(raw) || bytes.Contains(pointer, []byte("app_id")) {
		t.Error(uploads, writes, d, err)
	}
	obj = []byte("corrupt")
	mu.Unlock()
	if err := Execute(t.Context(), runtime, append(args, "--existing")); err == nil {
		t.Error("accepted corrupted object")
	}
}
