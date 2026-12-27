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

// Fetch 下载本次审批指定的 S3 对象，不使用本机构建或缓存替代。
// 调用方负责创建私有临时目录并在编译后清理。
func Fetch(ctx context.Context, ns string, pin routing.DescriptorRef, path string) error {
	if !pin.Valid(ns) {
		return fmt.Errorf("invalid descriptor for %s", ns)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cfg, err := loadAWSConfig(ctx, awsConfigInput{Region: firstNonEmpty(env("AWS_REGION"), env("AWS_DEFAULT_REGION"), project.DefaultS3Region)})
	if err != nil {
		return err
	}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.UsePathStyle = envBool("FIREFLY_S3_FORCE_PATH_STYLE")
		if addr := env("FIREFLY_S3_ENDPOINT"); addr != "" {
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
