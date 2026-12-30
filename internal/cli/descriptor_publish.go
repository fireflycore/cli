package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/fireflycore/cli/internal/descriptor"
	"github.com/fireflycore/cli/internal/release"
	shared "github.com/fireflycore/go-control-contract/descriptor"
	"github.com/fireflycore/go-control-contract/routing"
	"github.com/spf13/cobra"
)

// newDescriptorPublishCommand 将版本化对象与协议指针一起发布，无需业务仓配置或路由清单。
func newDescriptorPublishCommand(runtime Runtime) *cobra.Command {
	var opts descriptor.PushOptions
	var addr string
	var existing bool
	cmd := &cobra.Command{
		Use:   "publish",
		Short: "Verify a versioned descriptor and update its Consul pointer",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			opts.Root = runtime.WorkDir
			preview := opts
			preview.DryRun = true
			p, err := descriptor.Push(ctx, preview)
			if err != nil {
				return err
			}
			doc := routing.DescriptorCurrent{
				Schema:    routing.DescriptorSchema,
				Namespace: p.Namespace,
				Version:   p.Version,
				DescriptorRef: routing.DescriptorRef{
					Ref:    p.VersionedRef,
					SHA256: p.SHA256,
				},
			}
			raw, err := json.Marshal(doc)
			if err != nil {
				return err
			}
			if _, err = routing.ParseDescriptorCurrent(raw, p.Namespace); err != nil {
				return err
			}
			index, err := shared.Read(p.File, p.SHA256)
			if err != nil {
				return err
			}
			if err = index.ValidateHTTP(); err != nil {
				return err
			}
			key := routing.DescriptorKey(p.Namespace)
			p.DryRun = opts.DryRun
			writePushResult(cmd.OutOrStdout(), p)
			fmt.Fprintln(cmd.OutOrStdout(), "descriptor.current_key:", key)
			if opts.DryRun {
				return nil
			}
			c, err := release.NewConsul(addr, os.Getenv("CONSUL_HTTP_TOKEN"))
			if err != nil {
				return err
			}
			old, rev, err := c.Get(ctx, key)
			if err != nil {
				return err
			}
			unchanged := false
			// 首次写入从统一起点开始。已有产品沿用当前主次版本，同一文件允许幂等复核。
			if old == nil {
				if doc.Version != routing.FirstDescriptorVersion {
					return fmt.Errorf("first descriptor version must be %s, got %s", routing.FirstDescriptorVersion, doc.Version)
				}
			} else {
				current, err := routing.ParseDescriptorCurrent(old, p.Namespace)
				if err != nil {
					return err
				}
				unchanged = current == doc
				if current.Version == doc.Version && !unchanged {
					return fmt.Errorf("immutable descriptor version conflict for %s", doc.Version)
				}
				if !unchanged && !current.Precedes(doc) {
					return fmt.Errorf("expected the next patch after %s, got %s", current.Version, doc.Version)
				}
			}
			if !existing && !unchanged {
				opts.Expected = p
				if _, err = descriptor.Push(ctx, opts); err != nil {
					return err
				}
			}
			dir, err := os.MkdirTemp("", "firefly-descriptor-*")
			if err != nil {
				return err
			}
			defer os.RemoveAll(dir)
			if err = p.ReadBack(ctx, opts, filepath.Join(dir, "verified.pb")); err != nil {
				return err
			}
			if unchanged {
				after, latest, err := c.Get(ctx, key)
				if err != nil {
					return err
				}
				if latest != rev || !bytes.Equal(after, old) {
					return fmt.Errorf("descriptor pointer changed during verification")
				}
				fmt.Fprintln(cmd.OutOrStdout(), "unchanged: true")
				return nil
			}
			if err = c.PutDescriptor(ctx, doc, rev); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "published: true")
			return nil
		},
	}
	addPushFlags(cmd, &opts)
	cmd.Flags().StringVar(&addr, "consul", os.Getenv("CONSUL_HTTP_ADDR"), "Consul HTTP or HTTPS origin")
	cmd.Flags().BoolVar(&existing, "existing", false, "verify a previously uploaded immutable object")
	return cmd
}
