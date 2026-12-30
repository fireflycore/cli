package descriptor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/fireflycore/cli/internal/project"
	"github.com/fireflycore/go-control-contract/routing"
)

// sourceConfig 保存用于读取目标版本的 S3 寻址方式。
type sourceConfig struct {
	// 与上传相同的区域、认证配置名和端点。
	region, profile, endpoint string
	// 对象存储是否采用路径形式访问桶。
	pathStyle bool
}

// ReadBack 固定上传的存储参数与引用，不使用其他产品或默认 S3 地址代替。
func (p PushResult) ReadBack(ctx context.Context, opts PushOptions, path string) error {
	return p.source.fetch(ctx, p.Namespace, routing.DescriptorRef{
		Ref:    p.VersionedRef,
		SHA256: p.SHA256,
	}, path, opts)
}

// Fetch 下载本次审批指定的 S3 对象，不使用本机构建或缓存替代。
// 调用方负责创建私有临时目录并在编译后清理。
func Fetch(ctx context.Context, ns string, pin routing.DescriptorRef, path string) error {
	src := sourceConfig{
		region:    firstNonEmpty(env("AWS_REGION"), env("AWS_DEFAULT_REGION"), project.DefaultS3Region),
		endpoint:  env("FIREFLY_S3_ENDPOINT"),
		pathStyle: envBool("FIREFLY_S3_FORCE_PATH_STYLE"),
	}
	return src.fetch(ctx, ns, pin, path, PushOptions{})
}

// fetch 使用指定存储配置回读对象，限制文件大小并核对内容摘要。
func (src sourceConfig) fetch(ctx context.Context, ns string, pin routing.DescriptorRef, path string, opts PushOptions) error {
	if !pin.Valid(ns) {
		return fmt.Errorf("invalid descriptor for %s", ns)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cfg, err := loadAWSConfig(ctx, awsConfigInput{
		Region:          src.region,
		Profile:         src.profile,
		AccessKeyId:     opts.AccessKeyId,
		SecretAccessKey: opts.SecretAccessKey,
		SessionToken:    opts.SessionToken,
	})
	if err != nil {
		return err
	}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.UsePathStyle = src.pathStyle
		if addr := src.endpoint; addr != "" {
			o.BaseEndpoint = aws.String(addr)
		}
		o.DisableLogOutputChecksumValidationSkipped = true
	})
	bucket, key, _ := strings.Cut(strings.TrimPrefix(pin.Ref, "s3://"), "/")
	res, err := client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return fmt.Errorf("read %s: %w", pin.Ref, err)
	}
	defer res.Body.Close()
	if aws.ToInt64(res.ContentLength) > routing.MaxDescriptorBytes {
		return fmt.Errorf("oversized descriptor %s", pin.Ref)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(res.Body, routing.MaxDescriptorBytes+1))
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if n == 0 || n > routing.MaxDescriptorBytes || hex.EncodeToString(h.Sum(nil)) != pin.SHA256 {
		return fmt.Errorf("descriptor size or sha256 mismatch for %s", pin.Ref)
	}
	return nil
}
