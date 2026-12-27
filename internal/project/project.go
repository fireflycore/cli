package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/fireflycore/cli/internal/fsutil"
	"gopkg.in/yaml.v3"
)

const (
	// ConfigDirName 是项目元信息目录名。
	ConfigDirName = ".firefly"
	// ConfigFileName 是项目元信息文件名。
	ConfigFileName = "project.yaml"
	// SchemaVersion 是当前 project.yaml schema 版本。
	SchemaVersion = "firefly.project.v1"

	// ProjectTypeService 表示业务服务项目。
	ProjectTypeService = "service"
	// ProjectTypeProto 表示 proto 项目。
	ProjectTypeProto = "proto"

	// DefaultLanguage 是默认项目语言。
	DefaultLanguage = "go"
	// DefaultNamespace 是默认服务命名空间。
	DefaultNamespace = "lhdht"
	// DefaultProtoSource 是 proto 项目默认 Buf build 来源。
	DefaultProtoSource = "."
	// DefaultProtoVersion 是 proto 项目默认 descriptor 发布版本。
	DefaultProtoVersion = "v0.0.1"
	// DefaultBootstrapFile 是默认启动配置路径。
	DefaultBootstrapFile = "conf/bootstrap.json"
	// DefaultBootstrapVersionPath 是默认版本字段路径，对应 bootstrapConf.app.version。
	DefaultBootstrapVersionPath = "app.version"
	// DefaultDescriptorDir 是 descriptor 默认输出目录。
	DefaultDescriptorDir = "dep/protobuf/gen"
	// DefaultDescriptorFileTemplate 是本地 descriptor 文件名模板。
	DefaultDescriptorFileTemplate = "${version}.pb"
	// DefaultProtoDescriptorFileTemplate 是 proto 项目本地版本化 descriptor 文件名模板。
	DefaultProtoDescriptorFileTemplate = "${namespace}/${version}.pb"
	// DefaultObjectKeyTemplate 是 S3 对象 key 模板。
	DefaultObjectKeyTemplate = "${service}/${version}.pb"
	// DefaultProtoObjectKeyTemplate 是 proto 项目版本化 S3 对象 key 模板。
	DefaultProtoObjectKeyTemplate = "${namespace}/${version}.pb"
	// DefaultDescriptorContentType 是 descriptor 上传时的默认 content type。
	DefaultDescriptorContentType = "application/octet-stream"
	// DefaultS3Region 是 S3 SDK 需要的默认 region。
	DefaultS3Region = "us-east-1"
	// DefaultS3Bucket 是 descriptor 主线使用的默认 bucket。
	DefaultS3Bucket = "descriptor"
)

// Config 对应 .firefly/project.yaml 的完整结构。
type Config struct {
	// Schema 标识配置文件格式版本。
	Schema string `yaml:"schema" json:"schema"`
	// Project 保存项目类型。
	Project ProjectConfig `yaml:"project,omitempty" json:"project,omitempty"`
	// Service 保存业务服务身份信息。
	Service ServiceConfig `yaml:"service,omitempty" json:"service,omitempty"`
	// Proto 保存 proto 项目信息。
	Proto ProtoConfig `yaml:"proto,omitempty" json:"proto,omitempty"`
	// Bootstrap 保存业务服务版本读取规则。
	Bootstrap BootstrapConfig `yaml:"bootstrap,omitempty" json:"bootstrap,omitempty"`
	// Descriptor 保存 proto 项目的 descriptor 本地和远端路径规则。
	Descriptor DescriptorConfig `yaml:"descriptor,omitempty" json:"descriptor,omitempty"`
	// S3 保存 proto 项目的 S3 兼容对象存储配置。
	S3 S3Config `yaml:"s3,omitempty" json:"s3,omitempty"`
}

// ProjectConfig 保存项目类型。
type ProjectConfig struct {
	// Type 是项目类型，支持 service 和 proto。
	Type string `yaml:"type" json:"type"`
}

// ServiceConfig 保存服务维度的基础元信息。
type ServiceConfig struct {
	// Name 是服务名。
	Name string `yaml:"name" json:"name"`
	// AppId 是 Firefly app id。
	AppId string `yaml:"app_id" json:"app_id"`
	// Namespace 是服务命名空间。
	Namespace string `yaml:"namespace" json:"namespace"`
	// Language 是项目语言。
	Language string `yaml:"language" json:"language"`
	// Module 是 Go module 名。
	Module string `yaml:"module" json:"module"`
}

// IsZero 允许序列化协议项目时省略服务配置。
func (cfg ServiceConfig) IsZero() bool {
	return cfg == ServiceConfig{}
}

// ProtoConfig 保存 proto 项目维度的基础元信息。
type ProtoConfig struct {
	// Namespace 是 proto 项目对应的 namespace。
	Namespace string `yaml:"namespace" json:"namespace"`
	// Repo 是 proto 来源标识，例如 lhdht/backend/proto。
	Repo string `yaml:"repo,omitempty" json:"repo,omitempty"`
	// Module 是 Buf module 名或本地 module 标识。
	Module string `yaml:"module,omitempty" json:"module,omitempty"`
	// Source 是 buf build 的来源目录或 module。
	Source string `yaml:"source" json:"source"`
	// Version 是本次 descriptor 发布版本。
	Version string `yaml:"version" json:"version"`
}

// BootstrapConfig 描述如何从启动配置读取服务版本。
type BootstrapConfig struct {
	// File 是启动配置文件路径。
	File string `yaml:"file" json:"file"`
	// VersionPath 是版本字段路径。
	VersionPath string `yaml:"version_path" json:"version_path"`
}

// IsZero 允许序列化协议项目时省略启动配置。
func (cfg BootstrapConfig) IsZero() bool {
	return cfg == BootstrapConfig{}
}

// DescriptorConfig 描述 descriptor 的文件和 URL 推导规则。
type DescriptorConfig struct {
	// Dir 是本地 descriptor 输出目录。
	Dir string `yaml:"dir" json:"dir"`
	// FileTemplate 是本地 descriptor 文件名模板。
	FileTemplate string `yaml:"file_template" json:"file_template"`
	// ObjectKeyTemplate 是 S3 object key 模板。
	ObjectKeyTemplate string `yaml:"object_key_template" json:"object_key_template"`
	// ContentType 是上传 descriptor 时使用的 content type。
	ContentType string `yaml:"content_type" json:"content_type"`
}

// IsZero 允许序列化服务项目时省略描述文件配置。
func (cfg DescriptorConfig) IsZero() bool {
	return cfg == DescriptorConfig{}
}

// S3Config 保存 S3 兼容对象存储配置。
type S3Config struct {
	// Profile 是 AWS shared config profile。
	Profile string `yaml:"profile" json:"profile"`
	// Region 是 S3 region。
	Region string `yaml:"region" json:"region"`
	// Endpoint 是 S3 兼容 endpoint。
	Endpoint string `yaml:"endpoint" json:"endpoint"`
	// Bucket 是目标 bucket。
	Bucket string `yaml:"bucket" json:"bucket"`
	// ForcePathStyle 控制是否使用 path-style 地址。
	ForcePathStyle bool `yaml:"force_path_style" json:"force_path_style"`
}

// IsZero 允许序列化服务项目时省略对象存储配置。
func (cfg S3Config) IsZero() bool {
	return cfg == S3Config{}
}

// InitOptions 是 project init 命令的输入参数。
type InitOptions struct {
	// Root 是项目根目录。
	Root string
	// ProjectType 是项目类型，支持 service 和 proto。
	ProjectType string
	// ServiceName 是服务名。
	ServiceName string
	// AppId 是 Firefly app id。
	AppId string
	// Namespace 是服务或 proto 项目命名空间。
	Namespace string
	// Language 是项目语言。
	Language string
	// Module 是 Go module 名。
	Module string
	// ProtoNamespace 是 proto 项目的 namespace。
	ProtoNamespace string
	// ProtoRepo 是 proto 来源标识。
	ProtoRepo string
	// ProtoModule 是 Buf module 名或本地 module 标识。
	ProtoModule string
	// ProtoSource 是 buf build 的来源目录或 module。
	ProtoSource string
	// ProtoVersion 是 proto 项目 descriptor 发布版本。
	ProtoVersion string
	// BootstrapFile 是启动配置文件路径。
	BootstrapFile string
	// VersionPath 是版本字段路径。
	VersionPath string
	// DescriptorDir 是 descriptor 输出目录。
	DescriptorDir string
	// FileTemplate 是 descriptor 文件名模板。
	FileTemplate string
	// ObjectKeyTemplate 是 S3 object key 模板。
	ObjectKeyTemplate string
	// ContentType 是上传 content type。
	ContentType string
	// S3Profile 是 AWS shared config profile。
	S3Profile string
	// S3Region 是 S3 region。
	S3Region string
	// S3Endpoint 是 S3 兼容 endpoint。
	S3Endpoint string
	// S3Bucket 是目标 bucket。
	S3Bucket string
	// ForcePathStyle 控制是否使用 path-style 地址。
	ForcePathStyle bool
	// Overwrite 控制是否覆盖已有 project.yaml。
	Overwrite bool
}

// Resolved 保存基于配置和版本推导出的发布信息。
type Resolved struct {
	// ConfigPath 是 project.yaml 路径。
	ConfigPath string
	// ProjectType 是项目类型。
	ProjectType string
	// Namespace 是服务或 proto 项目 namespace。
	Namespace string
	// IdentityChecks 记录启动配置与服务项目信息逐项比对的结果。
	IdentityChecks []CheckResult
	// Version 是从 bootstrapConf.app.version 或 proto.version 读取到的版本。
	Version string
	// DescriptorFile 是本地 descriptor 文件路径。
	DescriptorFile string
	// ObjectKey 是 S3 object key。
	ObjectKey string
	// VersionedRef 是版本化 descriptor 对象引用。
	VersionedRef string
}

// CheckStatus 是本地检查的单项状态。
type CheckStatus string

const (
	// CheckOK 表示检查通过。
	CheckOK CheckStatus = "ok"
	// CheckWarn 表示检查存在提醒但不阻断。
	CheckWarn CheckStatus = "warn"
	// CheckFailed 表示检查失败并应导致命令返回非零状态。
	CheckFailed CheckStatus = "failed"
)

// CheckResult 表示一条本地检查结果。
type CheckResult struct {
	// Name 是检查项名称。
	Name string
	// Status 是检查项状态。
	Status CheckStatus
	// Message 是检查结果说明。
	Message string
}

// ConfigPath 返回项目配置文件路径。
func ConfigPath(root string) string {
	return filepath.Join(root, ConfigDirName, ConfigFileName)
}

// Load 读取并解析项目配置。
func Load(root string) (*Config, string, error) {
	path := ConfigPath(root)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, path, err
	}
	var cfg Config
	if err = yaml.Unmarshal(data, &cfg); err != nil {
		return nil, path, err
	}
	sections, err := topLevelSections(data)
	if err != nil {
		return nil, path, err
	}
	cfg.ApplyDefaults()
	if cfg.Schema != SchemaVersion {
		return nil, path, fmt.Errorf("unsupported project schema %q", cfg.Schema)
	}
	if err = cfg.Validate(); err != nil {
		return nil, path, err
	}
	if err = cfg.ValidateTopLevelSections(sections); err != nil {
		return nil, path, err
	}
	return &cfg, path, nil
}

// Save 写入项目配置。
func Save(root string, cfg *Config, overwrite bool) (string, error) {
	path := ConfigPath(root)
	if !overwrite {
		if _, err := os.Stat(path); err == nil {
			return path, fmt.Errorf("%s already exists", path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return path, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return path, err
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return path, err
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return path, err
	}
	return path, os.WriteFile(path, data, 0644)
}

// NewConfig 根据命令输入构造项目配置。
func NewConfig(opts InitOptions) (*Config, error) {
	root := opts.Root
	if root == "" {
		var err error
		root, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}
	projectType := normalizeProjectType(opts.ProjectType)
	if projectType == "" {
		projectType = ProjectTypeService
	}
	if projectType != ProjectTypeService && projectType != ProjectTypeProto {
		return nil, unsupportedProjectTypeError(opts.ProjectType)
	}

	module := strings.TrimSpace(opts.Module)
	if module == "" {
		if value, err := fsutil.ReadModule(root); err == nil {
			module = value
		}
	}

	cfg := &Config{
		Schema: SchemaVersion,
		Project: ProjectConfig{
			Type: projectType,
		},
	}

	if projectType == ProjectTypeProto {
		cfg.Proto = ProtoConfig{
			Namespace: firstNonEmpty(opts.ProtoNamespace, opts.Namespace, DefaultNamespace),
			Repo:      strings.TrimSpace(opts.ProtoRepo),
			Module:    firstNonEmpty(opts.ProtoModule, module),
			Source:    firstNonEmpty(opts.ProtoSource, DefaultProtoSource),
			Version:   firstNonEmpty(opts.ProtoVersion, DefaultProtoVersion),
		}
		cfg.Descriptor = DescriptorConfig{
			Dir:               firstNonEmpty(opts.DescriptorDir, DefaultDescriptorDir),
			FileTemplate:      firstNonEmpty(opts.FileTemplate, DefaultProtoDescriptorFileTemplate),
			ObjectKeyTemplate: firstNonEmpty(opts.ObjectKeyTemplate, DefaultProtoObjectKeyTemplate),
			ContentType:       firstNonEmpty(opts.ContentType, DefaultDescriptorContentType),
		}
		cfg.S3 = S3Config{
			Profile:        strings.TrimSpace(opts.S3Profile),
			Region:         firstNonEmpty(opts.S3Region, DefaultS3Region),
			Endpoint:       strings.TrimSpace(opts.S3Endpoint),
			Bucket:         firstNonEmpty(opts.S3Bucket, DefaultS3Bucket),
			ForcePathStyle: opts.ForcePathStyle,
		}
	} else {
		cfg.Bootstrap = BootstrapConfig{
			File:        firstNonEmpty(opts.BootstrapFile, DefaultBootstrapFile),
			VersionPath: firstNonEmpty(opts.VersionPath, DefaultBootstrapVersionPath),
		}
		raw, err := cfg.Bootstrap.read(root)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		identity, err := raw.identity()
		if err != nil {
			return nil, err
		}
		service := firstNonEmpty(opts.ServiceName, identity.Name, filepath.Base(root))
		cfg.Service = ServiceConfig{
			Name:      service,
			AppId:     firstNonEmpty(opts.AppId, identity.AppId, service),
			Namespace: firstNonEmpty(opts.Namespace, identity.Namespace, DefaultNamespace),
			Language:  strings.ToLower(firstNonEmpty(opts.Language, DefaultLanguage)),
			Module:    module,
		}
	}

	cfg.ApplyDefaults()
	return cfg, nil
}

// ApplyDefaults 为可省略字段补默认值。
func (cfg *Config) ApplyDefaults() {
	if cfg.Schema == "" {
		cfg.Schema = SchemaVersion
	}
	cfg.Project.Type = normalizeProjectType(cfg.Project.Type)
	if cfg.Project.Type == "" {
		cfg.Project.Type = ProjectTypeService
	}
	if cfg.IsProtoProject() {
		if cfg.Descriptor.Dir == "" {
			cfg.Descriptor.Dir = DefaultDescriptorDir
		}
		if cfg.Proto.Namespace == "" {
			cfg.Proto.Namespace = DefaultNamespace
		}
		if cfg.Proto.Source == "" {
			cfg.Proto.Source = DefaultProtoSource
		}
		if cfg.Proto.Version == "" {
			cfg.Proto.Version = DefaultProtoVersion
		}
		if cfg.Descriptor.FileTemplate == "" {
			cfg.Descriptor.FileTemplate = DefaultProtoDescriptorFileTemplate
		}
		if cfg.Descriptor.ObjectKeyTemplate == "" {
			cfg.Descriptor.ObjectKeyTemplate = DefaultProtoObjectKeyTemplate
		}
		if cfg.Descriptor.ContentType == "" {
			cfg.Descriptor.ContentType = DefaultDescriptorContentType
		}
		if cfg.S3.Region == "" {
			cfg.S3.Region = DefaultS3Region
		}
		if cfg.S3.Bucket == "" {
			cfg.S3.Bucket = DefaultS3Bucket
		}
	} else {
		if cfg.Service.Language == "" {
			cfg.Service.Language = DefaultLanguage
		}
		if cfg.Service.Namespace == "" {
			cfg.Service.Namespace = DefaultNamespace
		}
		if cfg.Service.AppId == "" {
			cfg.Service.AppId = cfg.Service.Name
		}
		if cfg.Bootstrap.File == "" {
			cfg.Bootstrap.File = DefaultBootstrapFile
		}
		if cfg.Bootstrap.VersionPath == "" {
			cfg.Bootstrap.VersionPath = DefaultBootstrapVersionPath
		}
	}
}

// Validate 校验 project.yaml 中 CLI 直接依赖的字段。
func (cfg *Config) Validate() error {
	switch cfg.Project.Type {
	case ProjectTypeService:
		if !cfg.Descriptor.IsZero() {
			return fmt.Errorf("service project must not define descriptor config; descriptor publishing belongs to project.type=%s", ProjectTypeProto)
		}
		if !cfg.S3.IsZero() {
			return fmt.Errorf("service project must not define s3 config; descriptor publishing belongs to project.type=%s", ProjectTypeProto)
		}
		return nil
	case ProjectTypeProto:
		if !cfg.Service.IsZero() {
			return fmt.Errorf("proto project must not define service config; proto repositories publish descriptors by namespace")
		}
		if !cfg.Bootstrap.IsZero() {
			return fmt.Errorf("proto project must not define bootstrap config; proto.version is the descriptor release version")
		}
		if err := validateProtoTemplates(cfg); err != nil {
			return err
		}
		return nil
	default:
		return unsupportedProjectTypeError(cfg.Project.Type)
	}
}

// ValidateTopLevelSections 校验项目类型不应携带的顶层配置块。
func (cfg *Config) ValidateTopLevelSections(sections map[string]bool) error {
	if cfg.IsProtoProject() {
		if sections["service"] {
			return fmt.Errorf("proto project must not define service section; proto repositories publish descriptors by namespace")
		}
		if sections["bootstrap"] {
			return fmt.Errorf("proto project must not define bootstrap section; proto.version is the descriptor release version")
		}
	}
	return nil
}

// IsProtoProject 判断当前项目是否是 proto 项目。
func (cfg *Config) IsProtoProject() bool {
	return cfg.Project.Type == ProjectTypeProto
}

// Resolve 推导本地 descriptor 文件和远端对象路径。
func (cfg *Config) Resolve(root, configPath string) (*Resolved, error) {
	return cfg.ResolveWithVersion(root, configPath, "")
}

// ResolveWithVersion 推导本地 descriptor 文件和远端对象路径，可覆盖 proto 版本。
func (cfg *Config) ResolveWithVersion(root, configPath, versionOverride string) (*Resolved, error) {
	resolved := &Resolved{
		ConfigPath:  configPath,
		ProjectType: cfg.Project.Type,
		Namespace:   cfg.namespace(),
	}
	if !cfg.IsProtoProject() {
		raw, err := cfg.Bootstrap.read(root)
		if err != nil {
			return nil, err
		}
		resolved.Version, err = raw.version(cfg.Bootstrap.VersionPath)
		if err != nil {
			return nil, err
		}
		resolved.IdentityChecks = raw.checkIdentity(cfg.Service)
		return resolved, nil
	}

	version := firstNonEmpty(versionOverride, cfg.Proto.Version)
	if !validVersion(version) || strings.EqualFold(version, "current") {
		return nil, fmt.Errorf("invalid descriptor version %q", version)
	}
	resolved.Version = version

	vars := cfg.templateVars(version)
	fileName := expand(cfg.Descriptor.FileTemplate, vars)
	objectKey := filepath.ToSlash(expand(cfg.Descriptor.ObjectKeyTemplate, vars))
	resolved.DescriptorFile = filepath.Join(root, cfg.Descriptor.Dir, fileName)
	resolved.ObjectKey = objectKey
	resolved.VersionedRef = cfg.ResolveDescriptorObjectRef(objectKey)
	return resolved, nil
}

// bootstrapData 只在解析期间持有启动配置，避免将其他字段写入项目信息。
type bootstrapData map[string]any

// read 统一读取服务初始化和项目检查使用的启动配置。
func (b BootstrapConfig) read(root string) (bootstrapData, error) {
	path := b.File
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read bootstrap config: %w", err)
	}
	var raw map[string]any
	switch strings.ToLower(filepath.Ext(path)) {
	case ".yaml", ".yml":
		err = yaml.Unmarshal(data, &raw)
	default:
		err = json.Unmarshal(data, &raw)
	}
	if err != nil || raw == nil {
		return nil, fmt.Errorf("cannot parse bootstrap config %q as an object", b.File)
	}
	return raw, nil
}

// identity 只提取服务身份，拒绝格式不正确的已有字段。
func (raw bootstrapData) identity() (ServiceConfig, error) {
	var identity ServiceConfig
	for _, field := range []struct {
		// 身份字段所属的配置块和键名。
		section, key string
		// 对应的项目字段。
		dest *string
	}{
		{"service", "name", &identity.Name},
		{"service", "namespace", &identity.Namespace},
		{"app", "id", &identity.AppId},
	} {
		section, exists := raw[field.section]
		if !exists {
			continue
		}
		fields, ok := section.(map[string]any)
		if !ok {
			return ServiceConfig{}, fmt.Errorf("invalid bootstrap section %s", field.section)
		}
		value, exists := fields[field.key]
		if !exists {
			continue
		}
		text, ok := value.(string)
		if !ok || text == "" || text != strings.TrimSpace(text) {
			return ServiceConfig{}, fmt.Errorf("invalid bootstrap field %s.%s", field.section, field.key)
		}
		*field.dest = text
	}
	return identity, nil
}

// checkIdentity 只报告字段路径和结果，不回显启动配置中的值。
func (raw bootstrapData) checkIdentity(expected ServiceConfig) []CheckResult {
	identity, err := raw.identity()
	if err != nil {
		return []CheckResult{{Name: "bootstrap identity", Status: CheckFailed, Message: err.Error()}}
	}
	var results []CheckResult
	for _, field := range []struct {
		// 启动配置中的字段路径。
		name string
		// 启动配置与项目配置中的身份值。
		actual, expected string
	}{
		{"service.name", identity.Name, expected.Name},
		{"service.namespace", identity.Namespace, expected.Namespace},
		{"app.id", identity.AppId, expected.AppId},
	} {
		result := CheckResult{Name: field.name, Status: CheckOK, Message: "matches bootstrap"}
		switch {
		case field.actual == "":
			result.Status, result.Message = CheckWarn, "missing in bootstrap"
		case field.actual != field.expected:
			result.Status, result.Message = CheckFailed, "project identity differs from bootstrap"
		}
		results = append(results, result)
	}
	return results
}

// version 读取版本标量，避免错误路径指向整个配置块时输出其内容。
func (raw bootstrapData) version(path string) (string, error) {
	value, ok := lookup(map[string]any(raw), strings.Split(path, "."))
	if !ok {
		return "", fmt.Errorf("bootstrap version path %q not found", path)
	}
	switch value.(type) {
	case string, int, uint64, float64:
	default:
		return "", fmt.Errorf("bootstrap version path %q must be a string or number", path)
	}
	version := strings.TrimSpace(fmt.Sprint(value))
	if version == "" {
		return "", fmt.Errorf("bootstrap version path %q is empty", path)
	}
	return version, nil
}

// ResolveDescriptorObjectRef 推导 proto descriptor 对象引用。
func (cfg *Config) ResolveDescriptorObjectRef(objectKey string) string {
	if cfg.IsProtoProject() && cfg.S3.Bucket != "" && objectKey != "" {
		return "s3://" + cfg.S3.Bucket + "/" + objectKey
	}
	if !cfg.IsProtoProject() {
		return ""
	}
	if cfg.S3.Endpoint == "" || cfg.S3.Bucket == "" || objectKey == "" {
		return ""
	}
	return strings.TrimRight(cfg.S3.Endpoint, "/") + "/" + cfg.S3.Bucket + "/" + objectKey
}

// ReadFireflyModules 从 go.mod 中提取 Firefly 依赖版本。
func ReadFireflyModules(root string) map[string]string {
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil
	}
	deps := make(map[string]string)
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		if strings.HasPrefix(fields[0], "github.com/fireflycore/") {
			deps[fields[0]] = fields[1]
		}
	}
	return deps
}

// Check 执行本地项目检查，不连接运行时组件。
func Check(root string) ([]CheckResult, *Config, *Resolved) {
	results := make([]CheckResult, 0, 12)
	add := func(name string, status CheckStatus, message string) {
		results = append(results, CheckResult{
			Name:    name,
			Status:  status,
			Message: message,
		})
	}

	cfg, path, err := Load(root)
	if err != nil {
		add("project config", CheckFailed, err.Error())
		return results, nil, nil
	}
	add("project config", CheckOK, path)
	add("project type", CheckOK, cfg.Project.Type)

	if !cfg.IsProtoProject() {
		if module, err := fsutil.ReadModule(root); err != nil {
			add("go.mod", CheckWarn, "go.mod not found or module line missing")
		} else {
			add("go.mod", CheckOK, module)
		}
		checkAnyFile(root, "makefile", []string{"Makefile", "makefile"}, "makefile exists", "Makefile or makefile missing", add)
	}
	if cfg.IsProtoProject() {
		checkFile(root, "buf.yaml", "buf.yaml exists", "buf.yaml missing", add)
	} else {
		checkFile(root, "buf.gen.yaml", "buf.gen.yaml exists", "buf.gen.yaml missing", add)
		manifest := filepath.Join(root, "dep", "protobuf", "gen", "capability.json")
		if _, err := os.Stat(manifest); err != nil {
			add("capability", CheckWarn, "capability.json not found")
		} else {
			add("capability", CheckOK, manifest)
		}
	}

	resolved, err := cfg.Resolve(root, path)
	if err != nil {
		if cfg.IsProtoProject() {
			add("proto version", CheckFailed, err.Error())
		} else {
			add("bootstrap version", CheckFailed, err.Error())
		}
	} else {
		if cfg.IsProtoProject() {
			add("proto version", CheckOK, resolved.Version)
		} else {
			add("bootstrap version", CheckOK, resolved.Version)
			results = append(results, resolved.IdentityChecks...)
		}
		if cfg.IsProtoProject() {
			if _, err = os.Stat(resolved.DescriptorFile); err != nil {
				add("descriptor file", CheckWarn, fmt.Sprintf("%s not found", resolved.DescriptorFile))
			} else {
				add("descriptor file", CheckOK, resolved.DescriptorFile)
			}
		}
	}

	if cfg.IsProtoProject() {
		endpoint := firstNonEmpty(os.Getenv("FIREFLY_S3_ENDPOINT"), cfg.S3.Endpoint)
		if endpoint == "" {
			add("s3 endpoint", CheckWarn, "s3.endpoint and FIREFLY_S3_ENDPOINT are empty")
		} else if _, err = url.ParseRequestURI(endpoint); err != nil {
			add("s3 endpoint", CheckWarn, err.Error())
		} else {
			add("s3 endpoint", CheckOK, endpoint)
		}
		if cfg.S3.Bucket == "" {
			add("s3 bucket", CheckFailed, "s3.bucket is empty")
		} else {
			add("s3 bucket", CheckOK, cfg.S3.Bucket)
		}
		if hasCredentials(cfg.S3.Profile) {
			add("s3 credentials", CheckOK, "credential source detected")
		} else {
			add("s3 credentials", CheckWarn, "no env credentials, AWS profile, or ~/.aws/credentials detected")
		}
	}
	return results, cfg, resolved
}

// templateVars 构造模板变量。
func (cfg *Config) templateVars(version string) map[string]string {
	return map[string]string{
		"namespace":  cfg.namespace(),
		"module":     firstNonEmpty(cfg.Proto.Module, cfg.Service.Module),
		"repo":       cfg.Proto.Repo,
		"proto_repo": cfg.Proto.Repo,
		"source":     cfg.Proto.Source,
		"version":    version,
		"endpoint":   strings.TrimRight(cfg.S3.Endpoint, "/"),
		"bucket":     cfg.S3.Bucket,
	}
}

// namespace 按项目类型取得对应的命名空间。
func (cfg *Config) namespace() string {
	if cfg.IsProtoProject() {
		return cfg.Proto.Namespace
	}
	return cfg.Service.Namespace
}

// normalizeProjectType 规范化项目类型用于后续配置校验。
func normalizeProjectType(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

// validateProtoTemplates 限制协议项目可使用的路径模板。
func validateProtoTemplates(cfg *Config) error {
	templates := map[string]string{
		"descriptor.file_template":       cfg.Descriptor.FileTemplate,
		"descriptor.object_key_template": cfg.Descriptor.ObjectKeyTemplate,
	}
	for name, value := range templates {
		forbidden := forbiddenProtoTemplateVar(value)
		if forbidden != "" {
			return fmt.Errorf("proto project %s must not use %s; descriptor publishing is namespace-scoped", name, forbidden)
		}
	}
	return nil
}

// forbiddenProtoTemplateVar 识别不允许出现在协议项目模板中的变量。
func forbiddenProtoTemplateVar(value string) string {
	for _, name := range []string{"service", "app_id"} {
		token := "${" + name + "}"
		if strings.Contains(value, token) {
			return token
		}
	}
	return ""
}

// topLevelSections 收集顶层配置段，用于检查项目类型与配置是否匹配。
func topLevelSections(data []byte) (map[string]bool, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	sections := make(map[string]bool)
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return sections, nil
	}
	root := doc.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		key := root.Content[i]
		if key.Kind == yaml.ScalarNode {
			sections[key.Value] = true
		}
	}
	return sections, nil
}

// unsupportedProjectTypeError 返回带可用类型提示的配置错误。
func unsupportedProjectTypeError(value string) error {
	if normalizeProjectType(value) == "proto_repo" {
		return fmt.Errorf("unsupported project type %q; use %q for proto projects", value, ProjectTypeProto)
	}
	return fmt.Errorf("unsupported project type %q", value)
}

// lookup 按点分路径从通用 map 中读取值。
func lookup(value any, path []string) (any, bool) {
	// 路径为空时返回当前值。
	if len(path) == 0 {
		return value, true
	}
	// 按 map 类型读取下一层。
	switch typed := value.(type) {
	case map[string]any:
		next, ok := typed[path[0]]
		if !ok {
			return nil, false
		}
		return lookup(next, path[1:])
	case map[any]any:
		next, ok := typed[path[0]]
		if !ok {
			return nil, false
		}
		return lookup(next, path[1:])
	default:
		return nil, false
	}
}

// expand 替换 ${name} 形式的模板变量。
func expand(input string, vars map[string]string) string {
	// 按变量表逐个替换。
	out := input
	for key, value := range vars {
		out = strings.ReplaceAll(out, "${"+key+"}", value)
	}
	return out
}

// firstNonEmpty 返回第一个非空字符串。
func firstNonEmpty(values ...string) string {
	// 逐个 trim 后判断。
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// checkFile 检查文件是否存在。
func checkFile(root, name, okMessage, missingMessage string, add func(string, CheckStatus, string)) {
	// 缺失文件只提示 warn。
	if _, err := os.Stat(filepath.Join(root, name)); err != nil {
		add(name, CheckWarn, missingMessage)
		return
	}
	add(name, CheckOK, okMessage)
}

// checkAnyFile 检查任一候选文件是否存在。
func checkAnyFile(root, name string, candidates []string, okMessage, missingMessage string, add func(string, CheckStatus, string)) {
	// 任意候选路径存在即可通过。
	for _, candidate := range candidates {
		if _, err := os.Stat(filepath.Join(root, candidate)); err == nil {
			add(name, CheckOK, okMessage)
			return
		}
	}
	add(name, CheckWarn, missingMessage)
}

// hasCredentials 判断是否存在 AWS SDK 可用的凭证来源。
func hasCredentials(profile string) bool {
	// 环境变量中的 AK/SK 是最直接来源。
	if os.Getenv("AWS_ACCESS_KEY_ID") != "" && os.Getenv("AWS_SECRET_ACCESS_KEY") != "" {
		return true
	}
	// profile 交给 AWS SDK 默认链处理，这里只判断是否声明。
	if profile != "" || os.Getenv("AWS_PROFILE") != "" {
		return true
	}
	// 本地 credentials 文件存在也视为有凭证来源。
	if home, err := os.UserHomeDir(); err == nil {
		if _, err = os.Stat(filepath.Join(home, ".aws", "credentials")); err == nil {
			return true
		}
	}
	return false
}

// validVersion 验证可用于不可变对象路径的版本标识。
func validVersion(v string) bool {
	return v != "" && v != "." && v != ".." && !strings.ContainsAny(v, "/\\?#% \t\r\n")
}
