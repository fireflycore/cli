package release

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fireflycore/go-control-contract/routing"
)

func TestConsulOrigin(t *testing.T) {
	for _, addr := range []string{"http://192.0.2.1:8500", "http://consul.internal/", "https://example.org"} {
		for _, token := range []string{"", "test"} {
			if _, err := NewConsul(addr, token); err != nil {
				t.Errorf("%s: %v", addr, err)
			}
		}
	}
	for _, bad := range []string{
		"ftp://example.org",
		"//example.org",
		"http://",
		"http://example.org/#fragment",
		"http://example.org#",
		"http://example.org/%2F",
		"http://example.org?",
		"https://example.org/?query",
		"https://example.org/path",
		"https://user@example.org",
		"",
	} {
		if _, err := NewConsul(bad, "test"); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestConsulConditionalWriteAndNoRedirect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Consul-Token") != "stage-test" {
			t.Error("wrong role")
		}
		switch r.URL.Path {
		case "/v1/kv/candidate":
			if r.Method != "PUT" || r.URL.RawQuery != "cas=0" {
				t.Error("unconditional write")
			}
			_, _ = w.Write([]byte("false"))
		case "/v1/kv/read":
			if r.Method != "GET" || r.URL.RawQuery != "consistent" {
				t.Error("stale read")
			}
			_, _ = w.Write([]byte(`[{"Key":"different","Value":"MQ==","ModifyIndex":3}]`))
		case "/v1/kv/redirect":
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
		case "/v1/txn":
			var ops []struct {
				KV struct {
					Verb  string
					Key   string
					Value []byte
					Index uint64
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&ops); err != nil || r.Method != "PUT" || len(ops) != 4 ||
				ops[2].KV.Verb != "check-index" || ops[2].KV.Key != "peer" || ops[2].KV.Index != 42 || ops[3].KV.Verb != "check-not-exists" || ops[3].KV.Key != "new" ||
				ops[0].KV.Verb != "cas" || ops[0].KV.Key != "active" || ops[0].KV.Index != 9 ||
				ops[1].KV.Verb != "cas" || ops[1].KV.Key != "history/2" || ops[1].KV.Index != 0 ||
				string(ops[0].KV.Value) != "value" || string(ops[1].KV.Value) != "value" {
				t.Error(ops, err)
			}
			w.WriteHeader(http.StatusConflict)
		default:
			t.Error("unexpected request", r.URL.Path)
		}
	}))
	defer server.Close()
	c, err := NewConsul(server.URL, "stage-test")
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Create(t.Context(), "candidate", []byte("data")); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err = c.Commit(t.Context(), "active", "history/2", 9, []byte("value"), []Guard{
		{
			Key:   "peer",
			Index: 42,
		},
		{
			Key:   "new",
			Index: 0,
		},
	}); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	for _, path := range []string{"read", "redirect"} {
		if _, _, err = c.Get(t.Context(), path); err == nil {
			t.Fatal(path)
		}
	}
}

func TestRequireExactPassingCandidate(t *testing.T) {
	a := routing.Approval{
		Binding: routing.Binding{
			AppId:    "id",
			Service:  "orders",
			Protocol: "grpc",
			DNS:      "orders.svc",
			Port:     9090,
		},
		Digest: routing.Digest(nil),
	}
	var e entry
	e.Service.Id = "n"
	e.Service.Service = "orders"
	e.Service.Address = "127.0.0.1"
	e.Service.Port = 12345
	e.Service.Tags = []string{"cluster=a"}
	m := map[string]string{
		"app_id":          "id",
		"app_instance_id": "n",
		"app_name":        "orders",
		"env":             "dev",
		"namespace":       "demo",
		"protocol":        "grpc",
		"dns":             "orders.svc",
		"service_port":    "9090",
		"server_port":     "12345",
		"managed_port":    "0",
		"weight":          "1",
		"agent_id":        "host",
		"agent_run_id":    "run",
		"slot_generation": "2",
		"binding_digest":  a.Digest,
		"kernel_language": "go",
		"kernel_version":  "test",
		"version":         "test",
	}
	e.Service.Meta = m
	e.Checks = []routing.Check{
		{
			CheckId:   "service:n:tcp",
			ServiceId: "n",
			Status:    "passing",
		},
		{
			CheckId:   "service:n:agent-lease:run:2",
			ServiceId: "n",
			Status:    "passing",
		},
	}
	if !e.registration().Matches(scope, a.Binding, a.Digest) {
		t.Fatal("valid entry rejected")
	}
	e.Node.Address = e.Service.Address
	e.Service.Address = ""
	if !e.registration().Matches(scope, a.Binding, a.Digest) {
		t.Fatal("node address fallback rejected")
	}
	second := e
	second.Service.Meta = map[string]string{}
	for k, v := range m {
		second.Service.Meta[k] = v
	}
	second.Service.Meta["service_port"] = "9091"
	for _, entries := range [][]entry{{e, second}, {second, e}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(entries) }))
		defer srv.Close()
		client, err := NewConsul(srv.URL, "test")
		if err != nil {
			t.Fatal(err)
		}
		regs, err := client.Registrations(t.Context(), a.Binding.Service)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = selectCandidates(scope, a, regs); err == nil {
			t.Fatal("ambiguous port")
		}
	}
	for _, k := range []string{
		"agent_run_id",
		"slot_generation",
		"app_id",
		"app_instance_id",
		"env",
		"namespace",
		"dns",
		"protocol",
		"binding_digest",
		"service_port",
		"server_port",
		"managed_port",
		"weight",
	} {
		saved := m[k]
		m[k] = "foreign"
		if e.registration().Matches(scope, a.Binding, a.Digest) {
			t.Fatal(k)
		}
		m[k] = saved
	}
	e.Service.Tags = append(e.Service.Tags, "cluster=b")
	if e.registration().Matches(scope, a.Binding, a.Digest) {
		t.Fatal("conflicting cluster")
	}
	e.Service.Tags = e.Service.Tags[:1]
	e.Checks[1].Status = "critical"
	if e.registration().Matches(scope, a.Binding, a.Digest) {
		t.Fatal("critical lease")
	}
	e.Checks = e.Checks[:1]
	if e.registration().Matches(scope, a.Binding, a.Digest) {
		t.Fatal("absent lease")
	}
}

func TestPreflightDatacenterAndFilteredResponses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("dc") != "dc2" || !r.URL.Query().Has("consistent") {
			t.Error("incomplete query", r.URL)
		}
		w.Header().Set("X-Consul-Results-Filtered-By-ACLs", "true")
		if r.URL.Path == "/v1/kv/peer" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte("[]"))
	}))
	defer srv.Close()
	c, err := NewConsul(srv.URL, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	c.Datacenter = "dc2"
	if _, _, err = c.Get(t.Context(), "peer"); err == nil {
		t.Fatal("filtered pointer treated as absent")
	}
	if _, err = c.Registrations(t.Context(), "authz"); err == nil {
		t.Fatal("filtered health treated as empty")
	}
}
