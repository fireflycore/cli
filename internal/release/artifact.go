// Package release 构建、校验并发布第二版路由制品。
package release

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/fireflycore/go-control-contract/routing"
)

// Consul 默认的单键大小上限。规范对象必须整体写入同一个键。
const MaxObject = 512 << 10

// Bundle 保存已核验的清单及其引用的全部能力原文。
type Bundle struct {
	// 解码后的发布清单。
	Release routing.Release
	// 用于摘要核对和不可变写入的清单原文。
	Raw []byte
	// 按能力摘要索引的原始制品。
	Capabilities map[string][]byte
}

// readFile 限制本地对象大小并拒绝空文件。
func readFile(name string) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, MaxObject+1))
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || len(raw) > MaxObject {
		return nil, fmt.Errorf("%s: expected 1..%d bytes", name, MaxObject)
	}
	return raw, nil
}

// reader 按相对发布键读取本地或远端对象。
type reader func(context.Context, string) ([]byte, error)

// load 从清单逐项追溯并核对能力与授权。
func load(ctx context.Context, scope routing.Scope, digest string, get reader) (Bundle, error) {
	if !scope.Valid() || !routing.ValidDigest(digest) {
		return Bundle{}, errors.New("invalid release scope or digest")
	}
	raw, err := get(ctx, "releases/"+digest)
	if err != nil {
		return Bundle{}, err
	}
	r, err := routing.ParseRelease(raw, digest, scope)
	if err != nil {
		return Bundle{}, err
	}
	b := Bundle{
		Release:      r,
		Raw:          raw,
		Capabilities: make(map[string][]byte),
	}
	for _, a := range r.Services {
		data, err := get(ctx, "capabilities/"+a.Digest)
		if err != nil {
			return Bundle{}, err
		}
		c, err := routing.ParseCapability(data, a.Digest, a.Binding)
		if err != nil {
			return Bundle{}, fmt.Errorf("%s: %w", a.Binding.Service, err)
		}
		if err = a.Check(c); err != nil {
			return Bundle{}, err
		}
		b.Capabilities[a.Digest] = data
	}
	return b, nil
}

// Load 从本地制品目录加载指定范围和摘要的发布包。
func Load(dir string, scope routing.Scope, digest string) (Bundle, error) {
	return load(context.Background(), scope, digest, func(_ context.Context, key string) ([]byte, error) {
		return readFile(filepath.Join(dir, key))
	})
}

// Source 将一份构建能力与其目标部署配置明确配对。
type Source struct {
	// 目标服务的 bootstrap.json 路径。
	Bootstrap string
	// 随构建交付的无身份能力文件路径。
	Capability string
}

// bind 只提取发布所需字段，避免把应用密钥等配置写进制品或错误信息。
func (s Source) bind(scope routing.Scope) (routing.Capability, error) {
	config, err := readFile(s.Bootstrap)
	if err != nil {
		return routing.Capability{}, err
	}
	var cfg struct {
		// 只读取发布所需的应用字段。
		App struct {
			// 服务所属的应用标识。
			Id string `json:"id"`
			// 必须与目标发布环境一致。
			Env string `json:"env"`
		} `json:"app"`
		// 用于生成内部域名和逻辑端口的服务身份。
		Service routing.ServiceIdentity `json:"service"`
	}
	if json.Unmarshal(config, &cfg) != nil {
		return routing.Capability{}, fmt.Errorf("%s: invalid bootstrap JSON", s.Bootstrap)
	}
	if cfg.App.Env != scope.Env || cfg.Service.Namespace != scope.Namespace {
		return routing.Capability{}, fmt.Errorf("%s: app.env or service.namespace does not match release scope", s.Bootstrap)
	}
	raw, err := readFile(s.Capability)
	if err != nil {
		return routing.Capability{}, err
	}
	build, err := routing.ParseBuildCapability(raw)
	if err != nil {
		return routing.Capability{}, fmt.Errorf("%s: %w", s.Capability, err)
	}
	return build.Bind(cfg.Service.Binding(cfg.App.Id, build.Protocol))
}

// Input 描述相对基线构建新清单时的显式变更。
type Input struct {
	// 本地制品根目录。
	Dir string
	// 新清单适用的发布范围。
	Scope routing.Scope
	// 作为修改起点的清单摘要，留空表示首次构建。
	Base string
	// 需要新增或替换的服务及其构建能力。
	Capabilities []Source
	// 按服务名指定允许集群内部调用的完整方法。
	Allow []string
	// 从基线清单中移除的服务名。
	Remove []string
	// 本次提交的服务对外开放的域名、路径和方法。
	Expose []string
	// 带命名空间和版本号的转码描述文件地址。
	DescriptorRef string
	// 审核时确认的描述文件原始字节摘要。
	DescriptorSHA256 string
	// 显式构建不含任何服务的清单。
	Empty bool
}

// Build 保留基线中没有明确移除或替换的授权。
// 替换服务时必须重新列出全部获批方法。
func Build(in Input) (string, error) {
	if !in.Scope.Valid() || in.Dir == "" {
		return "", errors.New("invalid scope or artifact directory")
	}
	if in.Empty && (len(in.Capabilities)+len(in.Allow)+len(in.Remove)+len(in.Expose) > 0) {
		return "", errors.New("--empty cannot be combined with service changes")
	}
	services := map[string]routing.Approval{}
	var pin *routing.DescriptorRef
	if in.Base != "" {
		base, err := Load(in.Dir, in.Scope, in.Base)
		if err != nil {
			return "", err
		}
		pin = base.Release.Descriptor
		for _, a := range base.Release.Services {
			services[a.Binding.Service] = a
		}
	}
	if in.Empty {
		clear(services)
	}
	changed := map[string]bool{}
	for _, name := range in.Remove {
		if _, ok := services[name]; !ok {
			return "", fmt.Errorf("cannot remove absent service %q", name)
		}
		delete(services, name)
		changed[name] = true
	}
	objects := map[string][]byte{}
	parsed := map[string]routing.Capability{}
	for _, src := range in.Capabilities {
		c, err := src.bind(in.Scope)
		if err != nil {
			return "", err
		}
		raw, err := c.Marshal()
		if err != nil {
			return "", err
		}
		if len(raw) > MaxObject {
			return "", fmt.Errorf("%s: bound capability exceeds Consul KV limit", src.Capability)
		}
		d := routing.Digest(raw)
		name := c.Binding.Service
		if changed[name] {
			return "", fmt.Errorf("duplicate change for %q", name)
		}
		changed[name] = true
		services[name] = routing.Approval{
			Binding:         c.Binding,
			Digest:          d,
			InternalMethods: []string{},
		}
		objects[d] = raw
		parsed[d] = c
	}
	for _, grant := range in.Allow {
		name, method, ok := strings.Cut(grant, "=")
		a, exists := services[name]
		if !ok || !exists || !changed[name] {
			return "", fmt.Errorf("expected --allow service=/package.Service/Method for a supplied capability, got %q", grant)
		}
		a.InternalMethods = append(a.InternalMethods, method)
		services[name] = a
	}
	for _, grant := range in.Expose {
		name, raw, ok := strings.Cut(grant, "=")
		fields := strings.Fields(raw)
		a, exists := services[name]
		if !ok || !exists || !changed[name] || len(fields) < 3 || len(fields) > 4 {
			return "", fmt.Errorf("expected --expose 'service=host GRPC /pkg.Service/Method' or 'service=host VERB /path [FullMethod]' for a supplied capability, got %q", grant)
		}
		e := routing.Entry{
			Host: fields[0],
			Verb: fields[1],
			Path: fields[2],
		}
		if e.Verb == "GRPC" {
			if len(fields) != 3 {
				return "", errors.New("GRPC expects only a full method")
			}
			e = routing.Entry{
				Host:       e.Host,
				FullMethod: fields[2],
			}
		} else if len(fields) == 4 {
			e.FullMethod = fields[3]
		}
		a.External = append(a.External, e)
		services[name] = a
	}
	if len(services) == 0 && !in.Empty {
		return "", errors.New("use --empty to revoke an entire scope")
	}
	r := routing.Release{
		Version:  routing.Version,
		Scope:    in.Scope,
		Services: []routing.Approval{},
	}
	for _, a := range services {
		if c, ok := parsed[a.Digest]; ok {
			if err := a.Check(c); err != nil {
				return "", err
			}
		}
		for _, e := range a.External {
			if e.Verb != "" && e.FullMethod != "" {
				r.Descriptor = pin
			}
		}
		r.Services = append(r.Services, a)
	}
	if in.DescriptorRef != "" || in.DescriptorSHA256 != "" {
		r.Descriptor = &routing.DescriptorRef{
			Ref:    in.DescriptorRef,
			SHA256: in.DescriptorSHA256,
		}
	}
	raw, err := r.Marshal()
	if err != nil {
		return "", err
	}
	if len(raw) > MaxObject {
		return "", errors.New("release exceeds Consul KV limit")
	}
	for d, data := range objects {
		if err = storeFile(filepath.Join(in.Dir, "capabilities", d), data); err != nil {
			return "", err
		}
	}
	d := routing.Digest(raw)
	if err = storeFile(filepath.Join(in.Dir, "releases", d), raw); err != nil {
		return "", err
	}
	_, err = Load(in.Dir, in.Scope, d)
	return d, err
}

// storeFile 保存不可变制品，已有文件必须逐字节相同。
func storeFile(path string, raw []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".artifact-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(raw)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Link(f.Name(), path); err != nil && !os.IsExist(err) {
		return err
	}
	got, err := readFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(raw, got) {
		return fmt.Errorf("immutable object differs at %s", path)
	}
	return nil
}

// Change 表示一个服务在两份清单之间的变更。
type Change struct {
	// 变更涉及的逻辑服务名。
	Service string `json:"service"`
	// 变更前转码入口使用的描述文件。
	PreviousDescriptor *routing.DescriptorRef `json:"previous_descriptor,omitempty"`
	// 变更后转码入口使用的描述文件。
	Descriptor *routing.DescriptorRef `json:"descriptor,omitempty"`
	// 基线授权，新增服务时为空。
	Before *routing.Approval `json:"before"`
	// 候选授权，移除服务时为空。
	After *routing.Approval `json:"after"`
}

// Diff 逐服务比较授权和所依赖的转码描述文件。
func Diff(before, after routing.Release) []Change {
	all := map[string]Change{}
	for _, a := range before.Services {
		all[a.Binding.Service] = Change{
			Service: a.Binding.Service,
			Before:  &a,
		}
	}
	for _, a := range after.Services {
		name := a.Binding.Service
		v := all[name]
		v.Service = name
		v.After = &a
		all[name] = v
	}
	out := []Change{}
	for _, c := range all {
		c.PreviousDescriptor = descriptorFor(before, c.Before)
		c.Descriptor = descriptorFor(after, c.After)
		if c.Before != nil && c.After != nil && samePin(c.PreviousDescriptor, c.Descriptor) && slices.Equal(c.Before.External, c.After.External) && c.Before.Binding == c.After.Binding && c.Before.Digest == c.After.Digest && slices.Equal(c.Before.InternalMethods, c.After.InternalMethods) {
			continue
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b Change) int { return strings.Compare(a.Service, b.Service) })
	return out
}

// descriptorFor 只为实际使用转码的服务选择描述文件。
func descriptorFor(r routing.Release, a *routing.Approval) *routing.DescriptorRef {
	if a != nil && slices.ContainsFunc(a.External, func(e routing.Entry) bool { return e.Verb != "" && e.FullMethod != "" }) {
		return r.Descriptor
	}
	return nil
}

// samePin 按对象地址和内容摘要比较两份可选引用。
func samePin(a, b *routing.DescriptorRef) bool { return a == b || a != nil && b != nil && *a == *b }
