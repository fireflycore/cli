package descriptor

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/fireflycore/go-control-contract/routing"
)

func TestFetchPinnedDescriptor(t *testing.T) {
	for _, test := range []string{"correct", "digest", "oversized", "empty", "missing", "namespace"} {
		t.Run(test, func(t *testing.T) {
			raw := []byte("expected")
			pin := routing.DescriptorRef{
				Ref:    "s3://artifacts/demo/v1.0.0.pb",
				SHA256: routing.Digest(raw),
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if test == "namespace" || r.URL.Path != "/artifacts/demo/v1.0.0.pb" || r.Method != "GET" {
					t.Error("unexpected request", r.URL)
				}
				switch test {
				case "oversized":
					w.Header().Set("Content-Length", fmt.Sprint(routing.MaxDescriptorBytes+1))
				case "digest":
					w.Write([]byte("different"))
				case "empty":
					w.WriteHeader(200)
				case "missing":
					http.NotFound(w, r)
				default:
					w.Write(raw)
				}
			}))
			defer srv.Close()
			for k, v := range map[string]string{
				"AWS_PROFILE":                 "",
				"AWS_CONFIG_FILE":             os.DevNull,
				"AWS_SHARED_CREDENTIALS_FILE": os.DevNull,
				"AWS_EC2_METADATA_DISABLED":   "true",
				"AWS_ACCESS_KEY_ID":           "fixture",
				"AWS_SECRET_ACCESS_KEY":       "fixture",
				"FIREFLY_S3_FORCE_PATH_STYLE": "true",
				"FIREFLY_S3_ENDPOINT":         srv.URL,
			} {
				t.Setenv(k, v)
			}
			if test == "namespace" {
				pin.Ref = "s3://artifacts/other/v1.0.0.pb"
			}
			path := filepath.Join(t.TempDir(), "descriptor.pb")
			err := Fetch(t.Context(), "demo", pin, path)
			if (err == nil) != (test == "correct") {
				t.Fatal(test, err)
			}
			if err == nil {
				got, err := os.ReadFile(path)
				if err != nil || string(got) != string(raw) {
					t.Fatal("not the expected bytes", err)
				}
			}
		})
	}
}
