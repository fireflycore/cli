package release

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"

	"github.com/fireflycore/go-control-contract/routing"
)

// Store 限定发布工具对不可变对象、指针和健康目录的操作。
type Store interface {
	// Get 返回原始值和修改索引。索引为零表示键不存在。
	Get(context.Context, string) ([]byte, uint64, error)
	// Create 只允许首次创建，不覆盖已有内容。
	Create(context.Context, string, []byte) error
	// Commit 用索引条件原子提交指针、历史和相关范围的检查。
	Commit(ctx context.Context, active, history string, index uint64, data []byte, peers []Guard) error
	// Registrations 读取单个逻辑服务的健康登记。
	Registrations(context.Context, string) ([]routing.Registration, error)
}

// Publisher 在一个指定范围内执行预置、激活、回退和状态查询。
type Publisher struct {
	// 本次命令使用的发布存储。
	Store Store
	// 所有读写限定的发布范围。
	Scope routing.Scope
	// 激活与回退共用的联合预检实现。
	Compilers JointCompiler
}

// fetch 从远端加载并核验清单引用的全部能力。
func (p Publisher) fetch(ctx context.Context, digest string) (Bundle, error) {
	return load(ctx, p.Scope, digest, func(ctx context.Context, key string) ([]byte, error) {
		data, index, err := p.Store.Get(ctx, p.Scope.Prefix()+key)
		if err != nil {
			return nil, err
		}
		if index == 0 || len(data) > MaxObject {
			return nil, fmt.Errorf("missing or oversized %s", key)
		}
		return data, nil
	})
}

// Stage 在首次写入前先验证清单及其引用的全部能力。
// 发生并发冲突或响应丢失时，仅当回读字节完全相同才视为成功。
func (p Publisher) Stage(ctx context.Context, dir, digest string) error {
	b, err := Load(dir, p.Scope, digest)
	if err != nil {
		return err
	}
	put := func(key string, data []byte) error {
		key = p.Scope.Prefix() + key
		writeErr := p.Store.Create(ctx, key, data)
		got, index, readErr := p.Store.Get(ctx, key)
		if readErr != nil || index == 0 || !bytes.Equal(data, got) {
			return errors.Join(fmt.Errorf("cannot confirm immutable object %s", key), writeErr, readErr)
		}
		return nil
	}
	for _, a := range b.Release.Services {
		if err = put("capabilities/"+a.Digest, b.Capabilities[a.Digest]); err != nil {
			return err
		}
	}
	return put("releases/"+digest, b.Raw)
}

// State 保存生效代次和并发提交所需的修改索引。
type State struct {
	// 当前代次及其清单摘要。
	routing.Active
	// 提交时用于比较交换的 Consul 修改索引。
	Index uint64 `json:"modify_index"`
}

// history 生成指定代次的只追加历史键。
func history(generation uint64) string { return "history/" + strconv.FormatUint(generation, 10) }

// pointer 核验生效指针和历史记录是否来自同一事务。
func (p Publisher) pointer(ctx context.Context) (State, error) {
	if !p.Scope.Valid() {
		return State{}, errors.New("invalid scope")
	}
	prefix := p.Scope.Prefix()
	raw, index, err := p.Store.Get(ctx, prefix+"active")
	if err != nil {
		return State{}, err
	}
	if index == 0 {
		_, first, err := p.Store.Get(ctx, prefix+history(1))
		if err != nil {
			return State{}, err
		}
		if first != 0 {
			return State{}, errors.New("active missing with existing history, stop for recovery")
		}
		return State{}, nil
	}
	a, err := routing.ParseActive(raw)
	if err != nil {
		return State{}, err
	}
	row, i, err := p.Store.Get(ctx, prefix+history(a.Generation))
	if err != nil {
		return State{}, err
	}
	if i != index || !bytes.Equal(raw, row) {
		return State{}, errors.New("active differs from committed history")
	}
	if a.Generation < math.MaxUint64 {
		_, next, err := p.Store.Get(ctx, prefix+history(a.Generation+1))
		if err != nil {
			return State{}, err
		}
		if next != 0 {
			return State{}, errors.New("active behind history, read again")
		}
	}
	return State{
		Active: a,
		Index:  index,
	}, nil
}

// Status 校验当前选中的制品，无法证明代理已接收快照。
func (p Publisher) Status(ctx context.Context) (State, error) {
	s, err := p.pointer(ctx)
	if err != nil || s.Index == 0 {
		return s, err
	}
	if _, err = p.fetch(ctx, s.ReleaseDigest); err != nil {
		return s, err
	}
	again, err := p.pointer(ctx)
	if err != nil {
		return s, err
	}
	if s != again {
		return again, errors.New("active changed during verification")
	}
	return s, nil
}

// Request 描述已审核的切换目标和调用方看到的基线。
type Request struct {
	// 待激活清单的摘要。
	Digest string
	// 调用方确认的当前发布代次。
	Generation uint64
	// 读取生效指针时的 Consul 修改索引，用于比较交换。
	Index uint64
	// 回退所依据的历史代次，普通激活时为零。
	RollbackTo uint64
	// 调用方明确确认要移除的服务。
	Remove []string
	// 显式确认目标清单不再保留任何服务。
	Empty bool
}

// Activate 按相同规则预检普通激活和历史回退，再以新代次提交。
func (p Publisher) Activate(ctx context.Context, req Request) (State, error) {
	old, err := p.pointer(ctx)
	if err != nil {
		return State{}, err
	}
	if old.Generation != req.Generation || old.Index != req.Index || old.Generation == math.MaxUint64 {
		return old, fmt.Errorf("stale or exhausted generation, inspect generation=%d modify_index=%d", old.Generation, old.Index)
	}
	if old.ReleaseDigest == req.Digest {
		return old, errors.New("target already active")
	}
	next, err := p.fetch(ctx, req.Digest)
	if err != nil {
		return old, err
	}
	if req.RollbackTo != 0 {
		if req.RollbackTo >= old.Generation {
			return old, errors.New("rollback requires an earlier generation")
		}
		raw, i, err := p.Store.Get(ctx, p.Scope.Prefix()+history(req.RollbackTo))
		if err != nil {
			return old, err
		}
		a, err := routing.ParseActive(raw)
		if err != nil || i == 0 || a.Generation != req.RollbackTo || a.ReleaseDigest != req.Digest {
			return old, errors.New("rollback target does not match committed history")
		}
	}
	var prior routing.Release
	if old.Index != 0 {
		// 撤权不能依赖已经废弃的能力仍然健康。
		raw, _, err := p.Store.Get(ctx, p.Scope.Prefix()+"releases/"+old.ReleaseDigest)
		if err != nil {
			return old, err
		}
		prior, err = routing.ParseRelease(raw, old.ReleaseDigest, p.Scope)
		if err != nil {
			return old, err
		}
	}
	changes := Diff(prior, next.Release)
	removed := []string{}
	for _, c := range changes {
		if c.After == nil {
			removed = append(removed, c.Service)
		}
	}
	explicit := slices.Clone(req.Remove)
	slices.Sort(explicit)
	if req.Empty != (len(next.Release.Services) == 0) || req.Empty && len(explicit) > 0 || !req.Empty && !slices.Equal(explicit, removed) {
		return old, fmt.Errorf("confirm full withdrawal with --empty or list exact removals with --remove: %v", removed)
	}
	target := routing.Active{
		Generation:    old.Generation + 1,
		ReleaseDigest: req.Digest,
	}
	peers, err := p.preflight(ctx, next, target, changes)
	if err != nil {
		return old, fmt.Errorf("preflight: %w", err)
	}
	if err = ctx.Err(); err != nil {
		return old, err
	}
	raw, err := json.Marshal(target)
	if err != nil {
		return old, err
	}
	prefix := p.Scope.Prefix()
	writeErr := p.Store.Commit(ctx, prefix+"active", prefix+history(target.Generation), old.Index, raw, peers)
	// 已知冲突意味着本次审批失败，即使其他发布者选中了相同内容。
	if errors.Is(writeErr, ErrConflict) {
		return old, writeErr
	}
	seen, err := p.Status(ctx)
	if err != nil || seen.Active != target || seen.Index <= old.Index {
		return seen, errors.Join(errors.New("activation not confirmed, inspect status before any new decision"), writeErr, err)
	}
	return seen, nil
}

// subset 判断候选方法是否全部包含在原有授权中。
func subset(a, b []string) bool {
	for _, m := range a {
		if _, ok := slices.BinarySearch(b, m); !ok {
			return false
		}
	}
	return true
}

// ErrConflict 表示发布事务的并发条件不再成立，需重新核对基线。
var ErrConflict = errors.New("Consul CAS conflict, refresh status and review diff")
