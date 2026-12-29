package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/fireflycore/go-control-contract/descriptor"
	"github.com/fireflycore/go-control-contract/preflight"
	"github.com/fireflycore/go-control-contract/routing"
	"google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/proto"
	pb "google.golang.org/protobuf/types/descriptorpb"
)

var scope = routing.Scope{
	Env:       "dev",
	Cluster:   "a",
	Namespace: "demo",
}

type record struct {
	raw   []byte
	index uint64
}

type memory struct {
	mu      sync.Mutex
	rows    map[string]record
	index   uint64
	commits int
	fail    bool
	lost    bool
	offline bool
	tags    []string
}

func (m *memory) Get(_ context.Context, key string) ([]byte, uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.rows[key]
	return r.raw, r.index, nil
}
func (m *memory) Create(_ context.Context, key string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.rows[key]; ok {
		return ErrConflict
	}
	m.index++
	m.rows[key] = record{
		raw:   data,
		index: m.index,
	}
	if m.lost {
		return errors.New("create response lost")
	}
	return nil
}
func (m *memory) Registrations(_ context.Context, service string) ([]routing.Registration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.offline {
		return nil, errors.New("health unavailable")
	}
	var out []routing.Registration
	for key, r := range m.rows {
		if !strings.HasPrefix(key, scope.Prefix()+"bindings/") {
			continue
		}
		var b routing.Binding
		if err := json.Unmarshal(r.raw, &b); err != nil || b.Service != service {
			continue
		}
		out = append(out, routing.Registration{
			Service: service,
			Id:      "n",
			Address: "127.0.0.1",
			Port:    12345,
			Tags:    append([]string{"cluster=a"}, m.tags...),
			Meta: map[string]string{
				"app_id":          b.AppId,
				"app_instance_id": "n",
				"app_name":        service,
				"env":             "dev",
				"namespace":       "demo",
				"protocol":        b.Protocol,
				"dns":             b.DNS,
				"service_port":    fmt.Sprint(b.Port),
				"server_port":     "12345",
				"managed_port":    "0",
				"weight":          "1",
				"agent_id":        "host",
				"agent_run_id":    "run",
				"slot_generation": "1",
				"binding_digest":  routing.Digest(r.raw),
				"kernel_language": "go",
				"kernel_version":  "test",
				"version":         "test",
			},
			Checks: []routing.Check{
				{
					CheckId:   "service:n:tcp",
					ServiceId: "n",
					Status:    "passing",
				},
				{
					CheckId:   "service:n:agent-lease:run:1",
					ServiceId: "n",
					Status:    "passing",
				},
			},
		})
	}
	return out, nil
}

type testCompiler struct {
	plan  preflight.Plan
	check func(preflight.Input) error
}

func (c testCompiler) Deployment() preflight.Plan { return c.plan }
func (c testCompiler) Compile(_ context.Context, in preflight.Input) error {
	if c.check != nil {
		return c.check(in)
	}
	return nil
}
func compilers() testCompiler {
	d := preflight.Deployment{
		Env:        scope.Env,
		Cluster:    scope.Cluster,
		Datacenter: "dc1",
		Namespaces: []string{"demo", "peer"},
		Provider: preflight.Provider{
			Namespace: "demo",
			Service:   "authz",
		},
	}
	return testCompiler{
		plan: preflight.Plan{
			Sidecar: d,
			Gateway: d,
		},
	}
}

func (m *memory) Commit(_ context.Context, key, history string, index uint64, data []byte, peers []Guard) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.commits++
	for _, peer := range peers {
		if m.rows[peer.Key].index != peer.Index {
			return ErrConflict
		}
	}
	if m.fail {
		return errors.New("connection lost before commit")
	}
	if m.rows[key].index != index || m.rows[history].index != 0 {
		return ErrConflict
	}
	m.index++
	m.rows[key] = record{
		raw:   data,
		index: m.index,
	}
	m.rows[history] = m.rows[key]
	if m.lost {
		return errors.New("commit response lost")
	}
	return nil
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	config := filepath.Join(t.TempDir(), name+".json")
	data := fmt.Sprintf(`{"app":{"id":%q,"env":"dev"},"service":{"name":%q,"namespace":"demo","type":"svc","cluster_domain":"cluster.local","port":9090}}`, name, name)
	if err := os.WriteFile(config, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return config
}

// testDescriptor 提供完整协议，模拟发布预检重新读取同一个版本化 S3 对象。
func testDescriptor(t *testing.T, in *Input) []byte {
	t.Helper()
	opts := &pb.MethodOptions{}
	proto.SetExtension(opts, annotations.E_Http, &annotations.HttpRule{Pattern: &annotations.HttpRule_Get{Get: "/orders/{id}"}})
	s := &pb.ServiceDescriptorProto{Name: proto.String("Orders")}
	for _, name := range []string{"Read", "Create"} {
		m := &pb.MethodDescriptorProto{Name: proto.String(name), InputType: proto.String(".pkg.Payload"), OutputType: proto.String(".pkg.Payload")}
		if name == "Read" {
			m.Options = opts
		}
		s.Method = append(s.Method, m)
	}
	file := &pb.FileDescriptorProto{
		Name:        proto.String("orders.proto"),
		Package:     proto.String("pkg"),
		Syntax:      proto.String("proto3"),
		MessageType: []*pb.DescriptorProto{{Name: proto.String("Payload"), Field: []*pb.FieldDescriptorProto{{Name: proto.String("id"), Number: proto.Int32(1), Type: pb.FieldDescriptorProto_TYPE_STRING.Enum()}}}},
		Service:     []*pb.ServiceDescriptorProto{s},
	}
	data, err := proto.Marshal(&pb.FileDescriptorSet{File: []*pb.FileDescriptorProto{file}})
	if err != nil {
		t.Fatal(err)
	}
	in.DescriptorPath = filepath.Join(t.TempDir(), "demo.pb")
	if err = os.WriteFile(in.DescriptorPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	in.DescriptorRef = "s3://artifacts/demo/v1.0.0.pb"
	in.DescriptorSHA256 = routing.Digest(data)
	return data
}
func build(t *testing.T, in Input) string {
	t.Helper()
	if !in.Empty && in.DescriptorRef == "" {
		testDescriptor(t, &in)
	}
	d, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func staged(t *testing.T) (Publisher, *memory, string, string, string) {
	t.Helper()
	m := &memory{
		rows: map[string]record{},
		lost: true,
	}
	p := Publisher{
		Store:     m,
		Scope:     scope,
		Compilers: compilers(),
	}
	dir := t.TempDir()
	file := fixture(t, "orders")
	in := Input{
		Scope:    scope,
		Dir:      dir,
		Services: []string{file, fixture(t, "authz")},
		Allow:    []string{"orders=/pkg.Orders/Read"},
	}
	data := testDescriptor(t, &in)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/artifacts/demo/v1.0.0.pb" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(server.Close)
	t.Setenv("AWS_ACCESS_KEY_ID", "fixture")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fixture")
	t.Setenv("FIREFLY_S3_ENDPOINT", server.URL)
	t.Setenv("FIREFLY_S3_FORCE_PATH_STYLE", "true")
	index, err := descriptor.Read(in.DescriptorPath, in.DescriptorSHA256)
	if err != nil {
		t.Fatal(err)
	}
	for path, method := range index {
		m.tags = append(m.tags, routing.RPC{Path: path, Signature: method.Signature}.Tag())
	}
	a := build(t, in)
	in.Allow = append(in.Allow, "orders=/pkg.Orders/Create")
	b := build(t, in)
	empty := build(t, Input{
		Scope: scope,
		Dir:   dir,
		Empty: true,
	})
	for _, d := range []string{a, b, empty, a} {
		if err := p.Stage(t.Context(), dir, d); err != nil {
			t.Fatal(err)
		}
	}
	if s, err := p.Status(t.Context()); err != nil || s.Index != 0 || m.commits > 0 {
		t.Fatal(s, err)
	}
	return p, m, a, b, empty
}

func TestBuildValidateAndDiff(t *testing.T) {
	path := fixture(t, "orders")
	other := fixture(t, "other")
	in := Input{
		Scope:    scope,
		Dir:      t.TempDir(),
		Services: []string{path, other},
		Allow:    []string{"orders=/pkg.Orders/Read"},
	}
	first := build(t, in)
	in.Services = []string{other, path}
	if first != build(t, in) {
		t.Fatal("order changed digest")
	}
	in.Base = first
	in.Services = []string{path}
	in.Allow = nil
	second := build(t, in)
	old, err := Load(in.Dir, scope, first)
	if err != nil {
		t.Fatal(err)
	}
	now, err := Load(in.Dir, scope, second)
	if err != nil {
		t.Fatal(err)
	}
	ch := Diff(old.Release, now.Release)
	if len(now.Release.Services) != 2 || len(ch) != 1 || ch[0].Service != "orders" || len(ch[0].After.InternalMethods) != 0 || len(ch[0].Before.InternalMethods) != 1 {
		t.Fatal(ch)
	}
	in.Services = nil
	in.Remove = []string{"other"}
	third := build(t, in)
	now, err = Load(in.Dir, scope, third)
	if err != nil || len(now.Release.Services) != 1 {
		t.Fatal(now, err)
	}
	if _, err = Load(in.Dir, routing.Scope{
		Env:       "other",
		Cluster:   "a",
		Namespace: "demo",
	}, third); err == nil {
		t.Fatal("wrong scope")
	}
	for _, bad := range []Input{
		{Services: []string{path, path}},
		{
			Services: []string{path},
			Allow:    []string{"orders=/pkg.Orders/Delete"},
		},
		{
			Services: []string{path},
			Allow:    []string{"orders=/pkg.Orders/Read", "orders=/pkg.Orders/Read"},
		},
		{
			Services: []string{path},
			Empty:    true,
		},
		{
			Remove: []string{"absent"},
			Base:   first,
		},
		{
			Allow: []string{"orders=/pkg.Orders/Create"},
			Base:  first,
		},
		{
			Remove: []string{"orders", "other"},
			Base:   first,
		},
		{},
	} {
		bad.Dir = in.Dir
		bad.Scope = scope
		testDescriptor(t, &bad)
		if _, err = Build(bad); err == nil {
			t.Fatal("invalid build", bad)
		}
	}
	bindingPath := filepath.Join(in.Dir, "bindings", now.Release.Services[0].Digest)
	if err = os.WriteFile(bindingPath, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	m := &memory{rows: map[string]record{}}
	p := Publisher{
		Store:     m,
		Scope:     scope,
		Compilers: compilers(),
	}
	if err = p.Stage(t.Context(), in.Dir, third); err == nil || len(m.rows) > 0 {
		t.Fatal("partial stage", err)
	}
	if _, err = Build(Input{
		Dir:      in.Dir,
		Scope:    scope,
		Services: []string{path},
	}); err == nil {
		t.Fatal("overwrote corrupt immutable file")
	}
}

// 旧版联合包可在停流后撤销整个范围。新版本只能从已核验的空清单继续推进代次。
func TestActivateAfterWithdrawal(t *testing.T) {
	ctx := t.Context()
	p, m, candidate, _, empty := staged(t)
	// CLI v0.2.0 在 dev/a/demo 上使用 --empty 生成的规范字节。
	const withdrawn = `{"version":2,"scope":{"env":"dev","cluster":"a","namespace":"demo"},"services":[]}`
	if empty != routing.Digest([]byte(withdrawn)) {
		t.Fatal("withdrawal encoding changed")
	}
	m.offline = true
	base, err := p.Activate(ctx, Request{Digest: empty, Empty: true})
	if err != nil {
		t.Fatal(err)
	}
	m.offline = false
	if _, err = p.Activate(ctx, Request{Digest: candidate}); err == nil || m.commits != 1 {
		t.Fatal("accepted zero generation after withdrawal")
	}
	next, err := p.Activate(ctx, Request{Digest: candidate, Generation: base.Generation, Index: base.Index})
	if err != nil || next.Generation != base.Generation+1 || next.Index <= base.Index {
		t.Fatal(next, err)
	}
	row := m.rows[scope.Prefix()+history(base.Generation)]
	previous, err := routing.ParseActive(row.raw)
	if err != nil || previous != base.Active || row.index != base.Index {
		t.Fatal("withdrawal history changed", previous, err)
	}
}

func TestEmptyRejectsDescriptorChanges(t *testing.T) {
	for _, in := range []Input{
		{DescriptorPath: "demo.pb"},
		{DescriptorRef: "s3://artifacts/demo/v1.0.0.pb"},
		{DescriptorSHA256: routing.Digest([]byte("demo"))},
	} {
		in.Dir, in.Scope, in.Empty = t.TempDir(), scope, true
		if _, err := Build(in); err == nil {
			t.Fatal("ignored descriptor change during withdrawal")
		}
	}
}

func TestLostResponseAndExplicitRollback(t *testing.T) {
	ctx := t.Context()
	p, m, a, b, empty := staged(t)
	first, err := p.Activate(ctx, Request{Digest: a})
	if err != nil || first.Generation != 1 || m.commits != 1 {
		t.Fatal(first, err)
	}
	req := Request{
		Digest:     b,
		Index:      first.Index,
		Generation: 1,
	}
	m.offline = true
	if _, err = p.Activate(ctx, req); err == nil || m.commits != 1 {
		t.Fatal("allowed expansion without endpoint")
	}
	m.offline = false
	m.fail = true
	if _, err = p.Activate(ctx, req); err == nil || m.commits != 2 {
		t.Fatal("retried or confirmed failed write")
	}
	m.fail = false
	second, err := p.Activate(ctx, req)
	if err != nil || second.Generation != 2 || m.commits != 3 {
		t.Fatal(second, err)
	}
	for _, bad := range []Request{
		{
			Digest:     a,
			Index:      first.Index,
			Generation: 2,
		},
		{
			Digest:     a,
			Index:      second.Index,
			Generation: 1,
		},
		{
			Digest:     a,
			Index:      second.Index,
			Generation: 2,
			RollbackTo: 2,
		},
		{
			Digest:     empty,
			Index:      second.Index,
			Generation: 2,
			RollbackTo: 1,
			Empty:      true,
		},
		{
			Digest:     empty,
			Index:      second.Index,
			Generation: 2,
		},
		{
			Digest:     a,
			Index:      second.Index,
			Generation: 2,
			Remove:     []string{"orders"},
		},
	} {
		if _, err = p.Activate(ctx, bad); err == nil || m.commits != 3 {
			t.Fatal("unexpected commit", bad)
		}
	}
	// 同一部署身份仅撤销部分方法
	m.offline = true
	third, err := p.Activate(ctx, Request{
		Digest:     a,
		Index:      second.Index,
		Generation: 2,
		RollbackTo: 1,
	})
	if err != nil || third.Generation != 3 || third.ReleaseDigest != a {
		t.Fatal(third, err)
	}
	last, err := p.Activate(ctx, Request{
		Digest:     empty,
		Index:      third.Index,
		Generation: 3,
		Empty:      true,
	})
	if err != nil || last.Generation != 4 || m.commits != 5 {
		t.Fatal(last, err)
	}
	delete(m.rows, scope.Prefix()+"active")
	if _, err = p.Activate(ctx, Request{Digest: a}); err == nil || !strings.Contains(err.Error(), "history") {
		t.Fatal("generation reset", err)
	}
}

func TestConcurrentActivation(t *testing.T) {
	p, m, a, b, _ := staged(t)
	m.lost = false
	var wg sync.WaitGroup
	results := make(chan error, 16)
	for i := range cap(results) {
		wg.Go(func() {
			d := []string{a, b}[i%2]
			_, err := p.Activate(t.Context(), Request{Digest: d})
			results <- err
		})
	}
	wg.Wait()
	close(results)
	success := 0
	for err := range results {
		if err == nil {
			success++
		}
	}
	st, err := p.Status(t.Context())
	if err != nil || success != 1 || st.Generation != 1 {
		t.Fatal(success, st, err)
	}
}

func TestCorruptObjectAndHistory(t *testing.T) {
	for _, kind := range []string{"bindings/", "releases/", "history/1", "active"} {
		t.Run(kind, func(t *testing.T) {
			p, m, a, b, _ := staged(t)
			s, err := p.Activate(t.Context(), Request{Digest: a})
			if err != nil {
				t.Fatal(err)
			}
			for key, r := range m.rows {
				if strings.HasPrefix(key, scope.Prefix()+kind) {
					r.raw = []byte(fmt.Sprintf("bad %s", kind))
					m.rows[key] = r
				}
			}
			if _, err = p.Status(t.Context()); err == nil {
				t.Fatal("accepted corruption")
			}
			if _, err = p.Activate(t.Context(), Request{
				Digest:     b,
				Generation: 1,
				Index:      s.Index,
			}); err == nil || m.commits != 1 {
				t.Fatal("activated damaged release")
			}
		})
	}
}

func TestExternalDiffAndActivation(t *testing.T) {
	p, m, d, _, _ := staged(t)
	s, err := p.Activate(t.Context(), Request{Digest: d})
	if err != nil {
		t.Fatal(err)
	}
	in := Input{
		Dir:      t.TempDir(),
		Scope:    scope,
		Services: []string{fixture(t, "orders"), fixture(t, "authz")},
		Allow:    []string{"orders=/pkg.Orders/Read"},
		Expose:   []string{"orders=api.example GRPC /pkg.Orders/Create"},
	}
	grant := build(t, in)
	if err = p.Stage(t.Context(), in.Dir, grant); err != nil {
		t.Fatal(err)
	}
	m.offline = true
	if _, err = p.Activate(t.Context(), Request{
		Digest:     grant,
		Generation: s.Generation,
		Index:      s.Index,
	}); err == nil {
		t.Fatal("external expansion skipped health")
	}
	m.offline = false
	s, err = p.Activate(t.Context(), Request{
		Digest:     grant,
		Generation: s.Generation,
		Index:      s.Index,
	})
	if err != nil {
		t.Fatal(err)
	}
	m.offline = true
	if _, err = p.Activate(t.Context(), Request{
		Digest:     d,
		Generation: s.Generation,
		Index:      s.Index,
	}); err != nil {
		t.Fatal("withdrawal requires healthy instance", err)
	}
	in.Base = grant
	in.Services = nil
	in.Allow = nil
	if _, err = Build(in); err == nil {
		t.Fatal("changed unchanged service")
	}
	in.Expose = nil
	if got := build(t, in); got != grant {
		t.Fatal(got)
	}
}
func TestDescriptorChangesAreReviewable(t *testing.T) {
	in := Input{
		Dir:      t.TempDir(),
		Scope:    scope,
		Services: []string{fixture(t, "orders")},
		Expose:   []string{"orders=api.example GET /orders/{id} /pkg.Orders/Read"},
	}
	if _, err := Build(in); err == nil {
		t.Fatal("missing descriptor")
	}
	testDescriptor(t, &in)
	before := build(t, in)
	in.Base = before
	in.Services = nil
	in.Expose = nil
	in.DescriptorRef = "s3://artifacts/demo/v1.0.1.pb"
	after := build(t, in)
	a, _ := Load(in.Dir, scope, before)
	b, _ := Load(in.Dir, scope, after)
	diff := Diff(a.Release, b.Release)
	if len(diff) != 1 || diff[0].Descriptor.Ref == diff[0].PreviousDescriptor.Ref {
		t.Fatal(diff)
	}
}

func TestNativeHTTPBindingDoesNotNeedDescriptor(t *testing.T) {
	path := fixture(t, "web")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, append([]byte(`{"protocol":"http",`), data[1:]...), 0600); err != nil {
		t.Fatal(err)
	}
	in := Input{Scope: scope, Dir: t.TempDir(), Services: []string{path}, Expose: []string{"web=web.test POST /events"}}
	digest, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Load(in.Dir, in.Scope, digest)
	if err != nil || b.Release.Descriptor != nil || b.Release.Services[0].Binding.Protocol != "http" {
		t.Fatal(err, b.Release)
	}
}
