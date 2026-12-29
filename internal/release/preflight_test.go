package release

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fireflycore/go-control-contract/preflight"
	"github.com/fireflycore/go-control-contract/routing"
)

func TestPreflightRejectsBeforeCommit(t *testing.T) {
	for _, test := range []string{"missing", "authz", "provider namespace", "scope", "compiler", "canceled", "unreadable peer"} {
		t.Run(test, func(t *testing.T) {
			p, m, d, _, _ := staged(t)
			c := compilers()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch test {
			case "missing":
				p.Compilers = nil
			case "authz":
				c.plan.Gateway.Provider.Service = "wrong"
				c.plan.Sidecar.Provider.Service = "wrong"
			case "provider namespace":
				c.plan.Gateway.Provider.Namespace = "peer"
			case "scope":
				c.plan.Gateway.Cluster = "elsewhere"
			case "unreadable peer":
				m.rows["firefly/routing/v2/dev/a/peer/active"] = record{
					raw:   []byte("damaged"),
					index: 7,
				}
			case "compiler":
				c.check = func(preflight.Input) error { return errors.New("compile failed") }
			case "canceled":
				c.check = func(preflight.Input) error {
					cancel()
					return nil
				}
			}
			if test != "missing" {
				p.Compilers = c
			}
			index := m.index
			if _, err := p.Activate(ctx, Request{Digest: d}); err == nil || m.index != index || m.commits != 0 {
				t.Fatal("failed preflight reached commit", err)
			}
		})
	}
}

// 即使两端都不配置端口，CLI 与独立编译器也必须拒绝偏离发布绑定的授权实例。
func TestPreflightRejectsMismatchedProviderPort(t *testing.T) {
	p, m, digest, _, _ := staged(t)
	c := compilers()
	c.check = func(in preflight.Input) error {
		n := in.Namespaces[0]
		endpoints := n.Endpoints["authz"]
		endpoints[0].Meta["service_port"] = "19443"
		for _, a := range n.Release.Services {
			if a.Binding.Service == "authz" {
				if _, err := selectCandidates(in.Target, a, endpoints); err == nil {
					t.Fatal("accepted conflicting authorization port")
				}
			}
		}
		return in.Validate()
	}
	p.Compilers = c
	if _, err := p.Activate(t.Context(), Request{Digest: digest}); err == nil || !strings.Contains(err.Error(), "invalid endpoint for authz.demo") || m.commits != 0 {
		t.Fatal("invalid authorization registration", err, m.commits)
	}
}

func TestPreflightRollbackCannotReuseEarlierApproval(t *testing.T) {
	p, m, a, b, _ := staged(t)
	first, err := p.Activate(t.Context(), Request{Digest: b})
	if err != nil {
		t.Fatal(err)
	}
	second, err := p.Activate(t.Context(), Request{
		Digest:     a,
		Index:      first.Index,
		Generation: first.Generation,
	})
	if err != nil {
		t.Fatal(err)
	}
	c := compilers()
	called := 0
	c.check = func(in preflight.Input) error {
		called++
		n := in.Namespaces[0]
		if in.Withdrawal || n.Active.ReleaseDigest != b || n.Active.Generation != 3 || len(n.Endpoints["orders"]) != 1 || len(n.Endpoints["authz"]) != 1 {
			t.Fatal(in)
		}
		return errors.New("staged compiler rejected rollback")
	}
	p.Compilers = c
	_, err = p.Activate(t.Context(), Request{
		Digest:     b,
		Generation: 2,
		Index:      second.Index,
		RollbackTo: 1,
	})
	if err == nil || called != 1 || m.commits != 2 || m.rows[scope.Prefix()+"history/3"].index != 0 || m.rows[scope.Prefix()+"active"].index != second.Index {
		t.Fatal("rollback failed to preflight", err, called)
	}
}

func TestPreflightPeerCreatedDuringBuild(t *testing.T) {
	p, m, d, _, _ := staged(t)
	m.lost = false
	c := compilers()
	c.check = func(preflight.Input) error {
		return m.Create(t.Context(), "firefly/routing/v2/dev/a/peer/active", []byte("concurrent pointer"))
	}
	p.Compilers = c
	_, err := p.Activate(t.Context(), Request{Digest: d})
	if !errors.Is(err, ErrConflict) || m.rows[scope.Prefix()+"active"].index != 0 || m.rows[scope.Prefix()+"history/1"].index != 0 {
		t.Fatal(err)
	}
}

func TestPreflightRejectsInvalidReceiptAndStripsEnvironment(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FIREFLY_ROUTING_ACTIVATE_TOKEN", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	check := compiler{
		plane:   "gateway",
		program: filepath.Join(dir, "test"),
		config:  filepath.Join(dir, "config"),
	}
	for _, output := range []string{"", `{"Plane":"sidecar"}`, `{"Plane":"gateway","Digest":"stale"}`} {
		script := "#!/bin/sh\n[ -z \"$FIREFLY_ROUTING_ACTIVATE_TOKEN$AWS_SECRET_ACCESS_KEY\" ] || exit 42\nprintf '%s' '" + output + "'\n"
		if err := os.WriteFile(check.program, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		check.checksum = routing.Digest([]byte(script))
		if _, err := check.run(t.Context(), []byte("candidate")); err == nil || !strings.Contains(err.Error(), "invalid gateway preflight receipt") {
			t.Fatal(err)
		}
	}
}

func TestPreflightHealthExpiresDuringCompilation(t *testing.T) {
	p, m, d, _, _ := staged(t)
	c := compilers()
	c.check = func(preflight.Input) error {
		m.offline = true
		return nil
	}
	p.Compilers = c
	if _, err := p.Activate(t.Context(), Request{Digest: d}); err == nil || !strings.Contains(err.Error(), "post-compile health") || m.commits != 0 {
		t.Fatal(err)
	}
}

func TestPreflightCannotSubstituteDifferentLease(t *testing.T) {
	p, m, d, _, _ := staged(t)
	c := compilers()
	c.check = func(in preflight.Input) error {
		in.Namespaces[0].Endpoints["authz"][0].Meta["slot_generation"] = "earlier"
		return nil
	}
	p.Compilers = c
	if _, err := p.Activate(t.Context(), Request{Digest: d}); err == nil || !strings.Contains(err.Error(), "no compiled endpoint still passing for authz") || m.commits != 0 {
		t.Fatal(err)
	}
}

func TestCompilerBundle(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "firefly")
	for _, goos := range []string{"darwin", "windows", "linux"} {
		want := "firefly-gateway-preflight"
		if goos == "windows" {
			want += ".exe"
		}
		if got := compilerPath(exe, "gateway", goos); got != filepath.Join(dir, want) {
			t.Fatal(got)
		}
	}
	path := compilerPath(exe, "sidecar", "linux")
	data := []byte("matching compiler")
	pin := routing.Digest(data)
	if verifyProgram(path, pin) == nil {
		t.Fatal("missing compiler accepted")
	}
	if err := os.WriteFile(path, data, 0700); err != nil {
		t.Fatal(err)
	}
	if verifyProgram(path, "") == nil {
		t.Fatal("unbound compiler accepted")
	}
	if err := verifyProgram(path, pin); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("different compiler"), 0700); err != nil {
		t.Fatal(err)
	}
	if verifyProgram(path, pin) == nil {
		t.Fatal("changed compiler accepted")
	}
}

// 两个摘要必须同时存在，单程序安装不读取部署文件或执行预检。
func TestNewCompilersRequiresJointBundle(t *testing.T) {
	sidecar, gateway := SidecarSHA256, GatewaySHA256
	t.Cleanup(func() {
		SidecarSHA256, GatewaySHA256 = sidecar, gateway
	})
	pin := routing.Digest([]byte("preflight"))
	dir := t.TempDir()
	for _, pair := range [][2]string{{}, {pin, ""}, {"", pin}, {pin, "invalid"}} {
		SidecarSHA256, GatewaySHA256 = pair[0], pair[1]
		_, err := NewCompilers(t.Context(), dir, "missing-a", "missing-b", scope)
		if err == nil || !strings.Contains(err.Error(), "joint CLI bundle") {
			t.Fatalf("unexpected result for incomplete bundle: %v", err)
		}
	}
}

func TestDescriptorOnlyChangesDoNotRequireUnrelatedInstances(t *testing.T) {
	const path = "/demo.Service/Get"
	before := routing.Approval{InternalMethods: []string{path}, Signatures: map[string]string{path: routing.Digest([]byte("v1"))}}
	after := before
	c := Change{Before: &before, After: &after, Descriptor: &routing.DescriptorRef{Ref: "s3://artifacts/demo/v2.0.0.pb"}}
	if requiresCandidate(c) || requiresCandidate(Change{After: &routing.Approval{}}) {
		t.Fatal("unchanged RPC or identity-only release requires a new instance")
	}
	after.Signatures = map[string]string{path: routing.Digest([]byte("v2"))}
	if !requiresCandidate(c) {
		t.Fatal("changed RPC schema skipped endpoint check")
	}
}

// 仅 TCP 和租约通过不足以放行新增方法，预检前后都须有兼容的实例。
func TestActivationRequiresApprovedRPCBeforeAndAfterCompilation(t *testing.T) {
	for _, during := range []bool{false, true} {
		p, m, _, digest, _ := staged(t)
		change := func() {
			for i, tag := range m.tags {
				if strings.HasPrefix(tag, "rpc=/pkg.Orders/Create@") {
					m.tags[i] = routing.RPC{Path: "/pkg.Orders/Create", Signature: routing.Digest([]byte("incompatible"))}.Tag()
				}
			}
		}
		if during {
			c := compilers()
			c.check = func(preflight.Input) error { change(); return nil }
			p.Compilers = c
		} else {
			change()
		}
		_, err := p.Activate(t.Context(), Request{Digest: digest})
		if err == nil || !strings.Contains(err.Error(), "/pkg.Orders/Create") || m.commits != 0 {
			t.Fatalf("during=%v: %v, commits=%d", during, err, m.commits)
		}
	}
}
