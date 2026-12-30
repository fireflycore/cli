package descriptor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/fireflycore/cli/internal/project"
)

// BuildOptions 表示 descriptor build 命令传入的参数。
type BuildOptions struct {
	// Root 是 proto 项目根目录。
	Root string
	// Version 覆盖 project.yaml 中的 proto.version。
	Version string
	// Source 覆盖 project.yaml 中的 proto.source。
	Source string
	// Out 覆盖版本化 descriptor 输出文件。
	Out string
	// Buf 是 Buf CLI 路径，默认 buf。
	Buf string
}

// BuildResult 表示 descriptor build 的结果。
type BuildResult struct {
	// ConfigPath 是 project.yaml 路径。
	ConfigPath string
	// Namespace 是 proto 项目 namespace。
	Namespace string
	// Version 是本次 descriptor 版本。
	Version string
	// Source 是 buf build 来源。
	Source string
	// File 是版本化 descriptor 文件。
	File string
	// SHA256 是 descriptor 文件 sha256 摘要。
	SHA256 string
	// Size 是 descriptor 文件字节数。
	Size int64
}

// PushOptions 表示 descriptor push 命令传入的参数。
type PushOptions struct {
	// Expected 是发布命令已核验的版本、存储位置和摘要。单独上传时无需预览。
	Expected *PushResult
	// Root 是业务服务或 proto 项目根目录。
	Root string
	// Version 覆盖 proto 项目中的 proto.version。
	Version string
	// File 显式覆盖本地 descriptor 文件路径。
	File string
	// Bucket 显式覆盖目标 bucket。
	Bucket string
	// Key 显式覆盖目标 object key。
	Key string
	// Endpoint 显式覆盖 S3 兼容 endpoint。
	Endpoint string
	// Region 显式覆盖 S3 region。
	Region string
	// Profile 指定 AWS shared config profile。
	Profile string
	// ForcePathStyle 控制是否使用 path-style 地址。
	ForcePathStyle bool
	// ContentType 覆盖上传对象 content type。
	ContentType string
	// AccessKeyId 是显式传入的 access key id。
	AccessKeyId string
	// SecretAccessKey 是显式传入的 secret access key。
	SecretAccessKey string
	// SessionToken 是 STS 临时凭证 token。
	SessionToken string
	// DryRun 表示只解析和计算摘要，不上传对象。
	DryRun bool
}

// PushResult 表示 descriptor push 的解析和上传结果。
type PushResult struct {
	// 上传与目标协议预检使用同一存储配置，结果中不保存凭证。
	source sourceConfig
	// ProjectType 是项目类型。
	ProjectType string
	// Namespace 是 proto 项目 namespace。
	Namespace string
	// Version 是 descriptor 版本。
	Version string
	// File 是最终使用的本地 descriptor 文件。
	File string
	// Bucket 是最终使用的目标 bucket。
	Bucket string
	// Key 是最终使用的 object key。
	Key string
	// VersionedRef 是最终输出的 versioned descriptor ref。
	VersionedRef string
	// SHA256 是 descriptor 文件 sha256 摘要。
	SHA256 string
	// Size 是 descriptor 文件字节数。
	Size int64
	// DryRun 表示本次没有真实上传。
	DryRun bool
}

// Build 调用 Buf CLI 生成 proto 项目的 whole-repo descriptor。
func Build(ctx context.Context, opts BuildOptions) (*BuildResult, error) {
	cfg, configPath, err := project.Load(opts.Root)
	if err != nil {
		return nil, err
	}
	if !cfg.IsProtoProject() {
		return nil, fmt.Errorf("descriptor build requires project.type=%s", project.ProjectTypeProto)
	}
	resolved, err := cfg.ResolveWithVersion(opts.Root, configPath, opts.Version)
	if err != nil {
		return nil, err
	}
	source := firstNonEmpty(opts.Source, cfg.Proto.Source, project.DefaultProtoSource)
	out := firstNonEmpty(opts.Out, resolved.DescriptorFile)
	out = absPath(opts.Root, out)
	if err = os.MkdirAll(filepath.Dir(out), 0755); err != nil {
		return nil, err
	}
	buf := firstNonEmpty(opts.Buf, "buf")
	args := []string{
		"build",
		source,
		"--as-file-descriptor-set",
		"--exclude-source-info",
		"-o",
		out,
	}
	cmd := exec.CommandContext(ctx, buf, args...)
	cmd.Dir = opts.Root
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("buf build failed: %w\n%s", err, strings.TrimSpace(string(output)))
	}
	sha, size, err := fileDigest(out)
	if err != nil {
		return nil, err
	}
	return &BuildResult{
		ConfigPath: configPath,
		Namespace:  resolved.Namespace,
		Version:    resolved.Version,
		Source:     source,
		File:       out,
		SHA256:     sha,
		Size:       size,
	}, nil
}

// Push 解析本地 descriptor 并按需上传到 S3 兼容对象存储。
func Push(ctx context.Context, opts PushOptions) (*PushResult, error) {
	cfg, configPath, err := project.Load(opts.Root)
	if err != nil {
		return nil, err
	}
	if !cfg.IsProtoProject() {
		return nil, fmt.Errorf("descriptor push requires project.type=%s", project.ProjectTypeProto)
	}
	resolved, err := cfg.ResolveWithVersion(opts.Root, configPath, opts.Version)
	if err != nil {
		return nil, err
	}
	file := absPath(opts.Root, firstNonEmpty(opts.File, resolved.DescriptorFile))
	bucket := firstNonEmpty(opts.Bucket, env("FIREFLY_S3_BUCKET"), cfg.S3.Bucket)
	key := firstNonEmpty(opts.Key, resolved.ObjectKey)
	endpoint := firstNonEmpty(opts.Endpoint, env("FIREFLY_S3_ENDPOINT"), cfg.S3.Endpoint)
	region := firstNonEmpty(opts.Region, env("AWS_REGION"), env("AWS_DEFAULT_REGION"), cfg.S3.Region, project.DefaultS3Region)
	profile := firstNonEmpty(opts.Profile, cfg.S3.Profile)
	contentType := firstNonEmpty(opts.ContentType, cfg.Descriptor.ContentType, project.DefaultDescriptorContentType)
	forcePathStyle := opts.ForcePathStyle || envBool("FIREFLY_S3_FORCE_PATH_STYLE") || cfg.S3.ForcePathStyle
	if bucket == "" {
		return nil, fmt.Errorf("s3 bucket is empty")
	}
	if key == "" || path.Clean(key) != key || strings.HasPrefix(key, "/") || strings.HasPrefix(key, "../") || strings.EqualFold(path.Base(key), "current.pb") || !strings.Contains(key, resolved.Version) {
		return nil, fmt.Errorf("expected a versioned descriptor key for %s", resolved.Version)
	}
	if file == "" {
		return nil, fmt.Errorf("descriptor file is empty")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("empty descriptor")
	}
	sum := sha256.Sum256(raw)
	result := &PushResult{
		source: sourceConfig{
			region:    region,
			profile:   profile,
			endpoint:  endpoint,
			pathStyle: forcePathStyle,
		},
		ProjectType:  resolved.ProjectType,
		Namespace:    resolved.Namespace,
		Version:      resolved.Version,
		File:         file,
		Bucket:       bucket,
		Key:          key,
		VersionedRef: "s3://" + bucket + "/" + key,
		SHA256:       hex.EncodeToString(sum[:]),
		Size:         int64(len(raw)),
		DryRun:       opts.DryRun,
	}
	if opts.DryRun {
		return result, nil
	}
	// 对象只允许首次创建。配置或本地文件发生变化时，在发送 PUT 前拒绝占用版本号。
	if expected := opts.Expected; expected != nil &&
		(result.VersionedRef != expected.VersionedRef || result.Version != expected.Version ||
			result.Namespace != expected.Namespace || result.SHA256 != expected.SHA256 || result.source != expected.source) {
		return nil, fmt.Errorf("descriptor or upload destination changed after verification")
	}
	awsCfg, err := loadAWSConfig(ctx, awsConfigInput{
		Region:          region,
		Profile:         profile,
		AccessKeyId:     opts.AccessKeyId,
		SecretAccessKey: opts.SecretAccessKey,
		SessionToken:    opts.SessionToken,
	})
	if err != nil {
		return nil, err
	}
	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.UsePathStyle = forcePathStyle
		if endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
	})
	if err = putObject(ctx, client, bucket, key, raw, contentType); err != nil {
		return nil, err
	}
	return result, nil
}

// awsConfigInput 保存 AWS SDK 配置加载参数。
type awsConfigInput struct {
	// Region 是 S3 region。
	Region string
	// Profile 是 AWS shared config profile。
	Profile string
	// AccessKeyId 是显式 access key id。
	AccessKeyId string
	// SecretAccessKey 是显式 secret access key。
	SecretAccessKey string
	// SessionToken 是 STS 临时凭证 token。
	SessionToken string
}

// putObject 使用条件创建上传对象，避免覆盖已有版本。
func putObject(ctx context.Context, client *s3.Client, bucket, key string, raw []byte, contentType string) error {
	sum := sha256.Sum256(raw)
	_, err := client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:         aws.String(bucket),
		Key:            aws.String(key),
		Body:           bytes.NewReader(raw),
		ContentType:    aws.String(contentType),
		IfNoneMatch:    aws.String("*"),
		ChecksumSHA256: aws.String(base64.StdEncoding.EncodeToString(sum[:])),
	})
	return err
}

// loadAWSConfig 按项目和命令行参数初始化上传使用的 AWS 配置。
func loadAWSConfig(ctx context.Context, input awsConfigInput) (aws.Config, error) {
	opts := []func(*awsconfig.LoadOptions) error{
		awsconfig.WithRegion(input.Region),
	}
	if input.Profile != "" {
		opts = append(opts, awsconfig.WithSharedConfigProfile(input.Profile))
	}
	if input.AccessKeyId != "" || input.SecretAccessKey != "" || input.SessionToken != "" {
		if input.AccessKeyId == "" || input.SecretAccessKey == "" {
			return aws.Config{}, fmt.Errorf("access key id and secret access key must be set together")
		}
		opts = append(opts, awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(
			input.AccessKeyId,
			input.SecretAccessKey,
			input.SessionToken,
		)))
	}
	return awsconfig.LoadDefaultConfig(ctx, opts...)
}

// absPath 相对路径以项目根目录为基准解析。
func absPath(root, path string) string {
	path = strings.TrimSpace(path)
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(root, path)
}

// fileDigest 计算文件 sha256 和字节数。
func fileDigest(path string) (string, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, fmt.Errorf("descriptor file not found: %s", path)
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, file)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hash.Sum(nil)), size, nil
}

// env 读取环境变量并去掉首尾空白。
func env(key string) string {
	return strings.TrimSpace(os.Getenv(key))
}

// envBool 解析常见布尔环境变量值。
func envBool(key string) bool {
	switch strings.ToLower(env(key)) {
	case "1", "true", "yes", "y":
		return true
	default:
		return false
	}
}

// firstNonEmpty 返回第一个非空字符串。
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
