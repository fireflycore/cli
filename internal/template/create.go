package template

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/fireflycore/cli/internal/fsutil"
	"github.com/fireflycore/go-control-contract/routing"
	"gopkg.in/yaml.v3"
)

const (
	// GoLanguage 是当前 CLI 支持的模板语言。
	GoLanguage = "go"
	// GoLayoutRepo 是 Firefly Go 服务模板仓库。
	GoLayoutRepo = "https://github.com/fireflycore/go-layout.git"
	// LatestVersion 表示使用模板仓库最新 tag。
	LatestVersion = "latest"
)

// moduleRegexp 限定可用于生成 Go 模块的名称。
var moduleRegexp = regexp.MustCompile(`^[A-Za-z0-9_~.-]+(/[A-Za-z0-9_~.-]+)*$`)

// projectNameRegexp 定义 create 允许的项目目录名格式。
var projectNameRegexp = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// CreateOptions 表示 create 命令创建服务时需要的参数。
type CreateOptions struct {
	// Root 是项目生成目标所在目录。
	Root string
	// CacheDir 是模板缓存根目录。
	CacheDir string
	// Name 是项目目录名。
	Name string
	// Language 是模板语言，目前只支持 go。
	Language string
	// TemplateVersion 是模板 tag 或 latest。
	TemplateVersion string
	// Module 是 Go module 名。
	Module string
	// AppId 是写入 bootstrap.json 的 app.id。
	AppId string
	// Service 是写入 bootstrap.json 的 service.name。
	Service string
}

// CreateResult 表示 create 命令完成后的结果。
type CreateResult struct {
	// Name 是创建的项目名。
	Name string
	// Path 是最终项目目录。
	Path string
	// Module 是最终写入的 Go module。
	Module string
	// TemplateVersion 是实际使用的模板版本。
	TemplateVersion string
	// TemplateRepo 是模板仓库地址。
	TemplateRepo string
}

// Create 基于 go-layout 模板创建 Firefly Go 服务项目。
func Create(ctx context.Context, opts CreateOptions) (*CreateResult, error) {
	// 规范化并校验输入。
	opts = normalizeCreateOptions(opts)
	if err := validateCreateOptions(opts); err != nil {
		return nil, err
	}
	// 解析 latest 到真实 tag。
	version, err := ResolveVersion(ctx, opts.TemplateVersion)
	if err != nil {
		return nil, err
	}
	// 确保模板已经缓存到本地。
	templateDir, err := EnsureCached(ctx, opts.CacheDir, version)
	if err != nil {
		return nil, err
	}
	// 先在私有目录中验证和改写模板，旧模板或生成失败不会留下半成品。
	target := filepath.Join(opts.Root, opts.Name)
	tmp, err := os.MkdirTemp(opts.Root, ".firefly-create-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	project := filepath.Join(tmp, opts.Name)
	if err = fsutil.CopyDir(templateDir, project); err != nil {
		return nil, err
	}
	if err = rewriteGoProject(project, opts, version); err != nil {
		return nil, err
	}
	// 不修改已存在的项目目录或符号链接。
	if _, err = os.Lstat(target); err == nil {
		return nil, fmt.Errorf("target already exists: %s", target)
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if err = os.Rename(project, target); err != nil {
		return nil, err
	}
	return &CreateResult{
		Name:            opts.Name,
		Path:            target,
		Module:          opts.Module,
		TemplateVersion: version,
		TemplateRepo:    GoLayoutRepo,
	}, nil
}

// normalizeCreateOptions 补齐 create 参数默认值。
func normalizeCreateOptions(opts CreateOptions) CreateOptions {
	// 目录名和标识字段统一去掉首尾空白。
	opts.Name = strings.TrimSpace(opts.Name)
	opts.Module = strings.TrimSpace(opts.Module)
	opts.AppId = strings.TrimSpace(opts.AppId)
	opts.Service = strings.TrimSpace(opts.Service)
	// 语言默认 go。
	opts.Language = strings.ToLower(strings.TrimSpace(opts.Language))
	if opts.Language == "" {
		opts.Language = GoLanguage
	}
	// 模板版本默认 latest。
	opts.TemplateVersion = strings.TrimSpace(opts.TemplateVersion)
	if opts.TemplateVersion == "" {
		opts.TemplateVersion = LatestVersion
	}
	// module 默认等于项目名。
	if opts.Module == "" {
		opts.Module = opts.Name
	}
	// app id 默认等于项目名。
	if opts.AppId == "" {
		opts.AppId = opts.Name
	}
	// service 默认等于项目名。
	if opts.Service == "" {
		opts.Service = opts.Name
	}
	return opts
}

// validateCreateOptions 校验 create 参数是否可以创建项目。
func validateCreateOptions(opts CreateOptions) error {
	// 目标根目录必须存在。
	if opts.Root == "" {
		return fmt.Errorf("root is required")
	}
	// 缓存目录必须可推导。
	if opts.CacheDir == "" {
		return fmt.Errorf("cache dir is required")
	}
	// 项目名不能为空且必须适合作为目录名。
	if opts.Name == "" {
		return fmt.Errorf("project name is required")
	}
	if !projectNameRegexp.MatchString(opts.Name) {
		return fmt.Errorf("invalid project name %q", opts.Name)
	}
	if !moduleRegexp.MatchString(opts.Module) || strings.Contains(opts.Module, "..") {
		return fmt.Errorf("invalid Go module %q", opts.Module)
	}
	// 当前只支持 Go 模板。
	if opts.Language != GoLanguage {
		return fmt.Errorf("unsupported language %q", opts.Language)
	}
	return nil
}

// ResolveVersion 将 latest 解析为 go-layout 最新 tag。
func ResolveVersion(ctx context.Context, version string) (string, error) {
	// 显式 tag 直接返回。
	version = strings.TrimSpace(version)
	if version != "" && version != LatestVersion {
		return version, nil
	}
	// 读取远端 tag 列表。
	output, err := runGit(ctx, "", "ls-remote", "--tags", "--refs", GoLayoutRepo)
	if err != nil {
		return "", err
	}
	// 提取 tag 名。
	tags := make([]string, 0)
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		if strings.HasPrefix(fields[1], "refs/tags/") {
			tags = append(tags, strings.TrimPrefix(fields[1], "refs/tags/"))
		}
	}
	if len(tags) == 0 {
		return "", fmt.Errorf("no tags found in %s", GoLayoutRepo)
	}
	// 按语义化版本排序，最后一个就是最新。
	sort.Slice(tags, func(i, j int) bool {
		return compareVersion(tags[i], tags[j]) < 0
	})
	return tags[len(tags)-1], nil
}

// EnsureCached 确保指定版本模板存在于本地缓存。
func EnsureCached(ctx context.Context, cacheDir, version string) (string, error) {
	// 模板缓存按仓库名和版本隔离。
	target := filepath.Join(cacheDir, "templates", "go-layout", version)
	if info, err := os.Stat(target); err == nil && info.IsDir() {
		return target, nil
	}
	// 创建父目录。
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return "", err
	}
	// 使用临时目录避免半截 clone 污染正式缓存。
	tmp := target + ".tmp-" + strconv.Itoa(os.Getpid())
	_ = os.RemoveAll(tmp)
	defer os.RemoveAll(tmp)
	// 克隆指定 tag。
	if _, err := runGit(ctx, "", "clone", "--depth", "1", "--branch", version, GoLayoutRepo, tmp); err != nil {
		return "", err
	}
	// 删除模板自身 git 元数据。
	if err := os.RemoveAll(filepath.Join(tmp, ".git")); err != nil {
		return "", err
	}
	// 原子迁移到正式缓存路径。
	if err := os.Rename(tmp, target); err != nil {
		return "", err
	}
	return target, nil
}

// rewriteGoProject 将模板内容改写为目标服务信息。
func rewriteGoProject(root string, opts CreateOptions, version string) error {
	// 读取模板原始 module，用于替换 import path。
	oldModule, err := fsutil.ReadModule(root)
	if err != nil {
		return err
	}
	// 写入目标 module。
	if err = fsutil.WriteModule(root, opts.Module); err != nil {
		return err
	}
	// 执行文本替换，不碰 git 元数据和锁文件。
	// go-layout 同时是模板模块名和默认项目名，按上下文一次替换，长规则在前。
	replacements := strings.NewReplacer(
		oldModule+"/", opts.Module+"/",
		`<package value="`+oldModule+`"`, `<package value="`+opts.Module+`"`,
		"go-layout", opts.Name,
	)
	skip := map[string]bool{
		".git":              true,
		"go.mod":            true,
		"rename_project.sh": true,
		".github":           true,
		"go.sum":            true,
		"LICENSE":           true,
		"project.md":        true,
	}
	if err = fsutil.ReplaceInTextFiles(root, replacements, skip); err != nil {
		return err
	}
	// 写入 bootstrap.json 中的服务身份。
	bootstrapPath := filepath.Join(root, "conf", "bootstrap.json")
	if err = fsutil.UpdateJSONFile(bootstrapPath, func(raw map[string]any) {
		fsutil.SetNestedString(raw, []string{"app", "id"}, opts.AppId)
		fsutil.SetNestedString(raw, []string{"service", "name"}, opts.Service)
	}); err != nil {
		return err
	}
	if err = checkCapabilityTemplate(root); err != nil {
		return err
	}
	// 用项目专属 README 覆盖模板 README。
	return writeReadme(root, opts, version)
}

// writeReadme 写入生成项目的 README。
func writeReadme(root string, opts CreateOptions, version string) error {
	// README 属于生成项目文档，使用中文方便团队维护。
	content := fmt.Sprintf(`# %s 服务

## 项目说明


## 基础信息

- language: %s
- template: %s
- module: %s

## 初始化运行

%s
make build
make test
%s

启动前配置服务依赖与验签公钥。发布时使用 --capability conf/bootstrap.json=dep/protobuf/gen/capability.json。将发布清单中本服务的 capability_digest 独立下发到 conf/bootstrap.json 的 sidecar_agent.capability_digest，再执行 make run。
`, opts.Name, opts.Language, version, opts.Module, "```bash", "```")
	return os.WriteFile(filepath.Join(root, "README.md"), []byte(content), 0644)
}

// runGit 执行 git 命令并返回标准输出。
func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	// 构造 git 子进程。
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	// 捕获 stderr 便于错误提示。
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), message)
	}
	return string(output), nil
}

// compareVersion 比较 v0.3.1 这类版本号。
func compareVersion(left, right string) int {
	// 解析为整数切片。
	lv := parseVersion(left)
	rv := parseVersion(right)
	// 逐段比较主版本、次版本和修订版本。
	for index := 0; index < 3; index++ {
		if lv[index] < rv[index] {
			return -1
		}
		if lv[index] > rv[index] {
			return 1
		}
	}
	// 数字段相同时用原始字符串稳定排序。
	return strings.Compare(left, right)
}

// parseVersion 将版本号解析成三段数字。
func parseVersion(version string) [3]int {
	// 去掉常见 v 前缀。
	version = strings.TrimPrefix(version, "v")
	// 只解析前三段。
	parts := strings.Split(version, ".")
	var result [3]int
	for index := 0; index < len(parts) && index < 3; index++ {
		value, _ := strconv.Atoi(parts[index])
		result[index] = value
	}
	return result
}

// checkCapabilityTemplate 验证模板的发布配置与聚合策略，不改写插件参数。
func checkCapabilityTemplate(root string) error {
	var cfg struct {
		// 只读取服务绑定所需的应用字段。
		App struct {
			// 服务所属的应用标识。
			Id string `json:"id"`
		} `json:"app"`
		// 用于生成内部域名和逻辑端口的服务身份。
		Service routing.ServiceIdentity `json:"service"`
		// 本机代理的部署配置。
		Sidecar struct {
			// 模板只预留摘要，具体值由部署方下发。
			Digest *string `json:"capability_digest"`
		} `json:"sidecar_agent"`
	}
	config, err := os.ReadFile(filepath.Join(root, "conf", "bootstrap.json"))
	if err != nil {
		return err
	}
	if err = json.Unmarshal(config, &cfg); err != nil {
		return err
	}
	if cfg.Sidecar.Digest == nil || *cfg.Sidecar.Digest != "" {
		return fmt.Errorf("template requires empty sidecar_agent.capability_digest")
	}
	if !cfg.Service.Binding(cfg.App.Id, "grpc").Valid() {
		return fmt.Errorf("invalid service configuration in bootstrap.json")
	}
	data, err := os.ReadFile(filepath.Join(root, "buf.gen.yaml"))
	if err != nil {
		return err
	}
	var doc struct {
		// 各生成插件的配置，仅检查能力生成器。
		Plugins []struct {
			// 本地插件的可执行文件名。
			Local string `yaml:"local"`
			// 能力生成器需要聚合全部输入。
			Strategy string `yaml:"strategy"`
			// Buf 支持单个参数和参数列表两种写法。
			Options yaml.Node `yaml:"opt"`
		} `yaml:"plugins"`
	}
	if err = yaml.Unmarshal(data, &doc); err != nil {
		return err
	}
	count := 0
	for _, plugin := range doc.Plugins {
		if plugin.Local != "protoc-gen-gateway-manifest" {
			continue
		}
		count++
		if plugin.Strategy != "all" {
			return fmt.Errorf("capability generator requires strategy: all")
		}
		var options []string
		if plugin.Options.Kind == yaml.ScalarNode {
			options = []string{plugin.Options.Value}
		} else if plugin.Options.Kind != 0 {
			if err = plugin.Options.Decode(&options); err != nil {
				return err
			}
		}
		for _, opt := range strings.Split(strings.Join(options, ","), ",") {
			key, _, _ := strings.Cut(opt, "=")
			switch strings.TrimSpace(key) {
			case "app_id", "service_name", "protocol", "dns", "logical_port":
				return fmt.Errorf("remove deployment option %q from capability generator", key)
			}
		}
	}
	if count != 1 {
		return fmt.Errorf("template requires exactly one capability generator")
	}
	return nil
}
