package release

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/fireflycore/cli/internal/descriptor"
	"github.com/fireflycore/go-control-contract/preflight"
	"github.com/fireflycore/go-control-contract/routing"
)

// Guard 在提交目标指针的同一事务中检查其他命名空间的指针。
// 索引为零时要求键仍不存在，防止两个命名空间同时首次发布。
type Guard struct {
	// 需要一起核对的其他命名空间生效键。
	Key string
	// 读取时的修改索引，零表示键必须仍不存在。
	Index uint64
}

// JointCompiler 约束两端在相同部署参数和输入下完成离线编译。
type JointCompiler interface {
	// Deployment 返回本轮冻结的部署参数。
	Deployment() preflight.Plan
	// Compile 校验实际生成的内部与外部路由资源。
	Compile(context.Context, preflight.Input) error
}

// requiresCandidate 判断本次变更是否引入需要验证可用性的新目标或授权。
func requiresCandidate(c Change) bool {
	if c.After == nil {
		return false
	}
	if len(c.After.InternalMethods) == 0 && len(c.After.External) == 0 {
		return false
	}
	if c.Before == nil || c.Before.Digest != c.After.Digest || !subset(c.After.InternalMethods, c.Before.InternalMethods) {
		return true
	}
	for path, sig := range c.After.Signatures {
		if c.Before.Signatures[path] != sig {
			return true
		}
	}
	// 转码规则还依赖 HTTP 注解中的 body 等选项，切换描述文件时须重新检查。
	return slices.ContainsFunc(c.After.External, func(e routing.Entry) bool {
		return !slices.Contains(c.Before.External, e) || e.Verb != "" && e.FullMethod != "" && !samePin(c.Descriptor, c.PreviousDescriptor)
	})
}

// preflight 组装候选和相关命名空间，编译后复查健康并返回事务条件。
func (p Publisher) preflight(ctx context.Context, next Bundle, target routing.Active, changes []Change) ([]Guard, error) {
	if p.Compilers == nil {
		return nil, errors.New("both control-plane compilers required")
	}
	plan := p.Compilers.Deployment()
	if err := plan.Validate(p.Scope); err != nil {
		return nil, err
	}
	required := map[string]bool{}
	for _, c := range changes {
		providerChanged := c.After != nil && plan.Gateway.Provider.Matches(p.Scope.Namespace, *c.After) && (c.Before == nil || c.After.Digest != c.Before.Digest)
		if requiresCandidate(c) || providerChanged {
			required[c.Service] = true
		}
	}
	in := preflight.Input{
		Target:     p.Scope,
		Plan:       plan,
		Withdrawal: len(required) == 0,
	}
	var guards []Guard
	dir, err := os.MkdirTemp("", "firefly-descriptors-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	add := func(b Bundle, a routing.Active) error {
		ns := b.Release.Scope.Namespace
		n := preflight.Namespace{
			Active:    a,
			Release:   b.Release,
			Bindings:  b.Bindings,
			Endpoints: map[string][]routing.Registration{},
		}
		if pin := b.Release.Descriptor; pin != nil {
			n.DescriptorPath = filepath.Join(dir, fmt.Sprintf("%d.pb", len(in.Namespaces)))
			if err := descriptor.Fetch(ctx, ns, *pin, n.DescriptorPath); err != nil {
				return err
			}
		}
		if err := n.VerifyDescriptor(); err != nil {
			return err
		}
		in.Namespaces = append(in.Namespaces, n)
		return nil
	}
	if err = add(next, target); err != nil {
		return nil, err
	}
	// 纯撤权、无授权身份预置及未改变获批方法的协议升级都不会引入新目标。
	// 撤权不应受其他命名空间可用性或实例健康状态阻塞。
	if !in.Withdrawal {
		names := slices.Concat(plan.Sidecar.Namespaces, plan.Gateway.Namespaces)
		slices.Sort(names)
		names = slices.Compact(names)
		// 两次写入与每个相关命名空间的索引检查必须放进同一事务。
		if len(names) > 63 {
			return nil, errors.New("too many namespaces for one Consul transaction")
		}
		for _, ns := range names {
			if ns == p.Scope.Namespace {
				continue
			}
			peer := p
			peer.Scope.Namespace = ns
			s, err := peer.pointer(ctx)
			if err != nil {
				return nil, fmt.Errorf("peer %s: %w", ns, err)
			}
			guards = append(guards, Guard{
				Key:   peer.Scope.Prefix() + "active",
				Index: s.Index,
			})
			if s.Index == 0 {
				continue
			}
			b, err := peer.fetch(ctx, s.ReleaseDigest)
			if err != nil {
				return nil, fmt.Errorf("peer %s: %w", ns, err)
			}
			if err = add(b, s.Active); err != nil {
				return nil, err
			}
		}
		if err = p.collectEndpoints(ctx, in, required, false); err != nil {
			return nil, err
		}
	}
	if err = in.Validate(); err != nil {
		return nil, err
	}
	if err = p.Compilers.Compile(ctx, in); err != nil {
		return nil, err
	}
	if !in.Withdrawal {
		if err = p.collectEndpoints(ctx, in, required, true); err != nil {
			return nil, fmt.Errorf("post-compile health: %w", err)
		}
	}
	return guards, nil
}

// 每轮按服务名读取一次目录，跨命名空间复用结果。
// 编译后只复查变更目标和授权服务，KV 事务无法锁定健康状态。
func (p Publisher) collectEndpoints(ctx context.Context, in preflight.Input, required map[string]bool, verify bool) error {
	cache := map[string][]routing.Registration{}
	for _, n := range in.Namespaces {
		scope := n.Release.Scope
		for _, a := range n.Release.Services {
			name := a.Binding.Service
			must := scope == p.Scope && required[name] || in.Plan.Gateway.Provider.Matches(scope.Namespace, a)
			if verify && !must {
				continue
			}
			if _, ok := cache[name]; !ok {
				regs, err := p.Store.Registrations(ctx, name)
				if err != nil {
					return fmt.Errorf("read health for %s: %w", name, err)
				}
				cache[name] = regs
			}
			endpoints, err := selectCandidates(scope, a, cache[name])
			if err != nil {
				return err
			}
			if must && len(endpoints) == 0 {
				return fmt.Errorf("no passing TCP and lease for %s.%s at %s", name, scope.Namespace, a.Digest)
			}
			if must {
				for path, sig := range a.Signatures {
					rpc := routing.RPC{Path: path, Signature: sig}
					matches := func(rows []routing.Registration) []routing.Registration {
						var selected []routing.Registration
						for _, e := range rows {
							if slices.Contains(e.Tags, rpc.Tag()) {
								selected = append(selected, e)
							}
						}
						return selected
					}
					now := matches(endpoints)
					if len(now) == 0 || verify && !stillPassing(matches(n.Endpoints[name]), now) {
						return fmt.Errorf("no verified passing endpoint for %s on %s", path, name)
					}
				}
			}
			if verify {
				if !stillPassing(n.Endpoints[name], endpoints) {
					return fmt.Errorf("no compiled endpoint still passing for %s.%s", name, scope.Namespace)
				}
			} else {
				n.Endpoints[name] = endpoints
			}
		}
	}
	return nil
}

// selectCandidates 根据获批绑定和指定检查筛选实际交给编译器的实例。
func selectCandidates(scope routing.Scope, a routing.Approval, rows []routing.Registration) ([]routing.Registration, error) {
	var chosen []routing.Registration
	for _, r := range rows {
		if port, ok := r.LogicalPort(scope, a.Binding); ok && port != a.Binding.Port {
			return nil, fmt.Errorf("conflicting logical ports for %s.%s", a.Binding.Service, scope.Namespace)
		}
		if r.Matches(scope, a.Binding, a.Digest) {
			chosen = append(chosen, r)
		}
	}
	return chosen, nil
}

// 两组实例均已通过绑定、摘要、TCP 检查和租约校验。
// 新接管的实例不能替代编译器实际审核过的实例。
func stillPassing(before, after []routing.Registration) bool {
	type instance struct {
		// 通过预检的 Consul 服务实例标识。
		id string
		// 编译路由时选用的实际连接地址。
		address string
		// 负责登记该实例的代理标识。
		agent string
		// 代理本次启动的标识，重启后会变化。
		run string
		// 代理本轮接管该端口的代次。
		generation string
		// 实例实际监听的端口。
		port int
	}
	key := func(r routing.Registration) instance {
		return instance{
			id:         r.Id,
			address:    r.Address,
			agent:      r.Meta["agent_id"],
			run:        r.Meta["agent_run_id"],
			generation: r.Meta["slot_generation"],
			port:       r.Port,
		}
	}
	seen := make(map[instance]bool, len(before))
	for _, r := range before {
		seen[key(r)] = true
	}
	for _, r := range after {
		if seen[key(r)] {
			return true
		}
	}
	return false
}
