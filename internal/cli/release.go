package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/fireflycore/cli/internal/release"
	"github.com/fireflycore/go-control-contract/routing"
	"github.com/spf13/cobra"
)

// NewReleaseCommand 构建发布子命令，区分本地制品操作和需要远端权限的操作。
func NewReleaseCommand(runtime Runtime) *cobra.Command {
	var scope routing.Scope
	root := &cobra.Command{
		Use:   "release",
		Short: "Manage v2 routing releases",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	flags := root.PersistentFlags()
	flags.StringVar(&scope.Env, "env", "", "deployment environment")
	flags.StringVar(&scope.Cluster, "cluster", "", "target cluster")
	flags.StringVar(&scope.Namespace, "namespace", "", "target namespace")
	root.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error {
		if !scope.Valid() {
			return errors.New("require valid --env, --cluster and --namespace")
		}
		return nil
	}
	local := func(name string) string {
		if filepath.IsAbs(name) {
			return name
		}
		return filepath.Join(runtime.WorkDir, name)
	}
	for _, name := range []string{"build", "validate", "diff", "stage", "activate", "rollback", "status"} {
		var in release.Input
		var sources []string
		var req release.Request
		var addr string
		var sidecar string
		var gateway string
		var dc string
		cmd := &cobra.Command{
			Use:          name,
			Args:         cobra.NoArgs,
			SilenceUsage: true,
		}
		f := cmd.Flags()
		if name == "build" || name == "validate" || name == "diff" || name == "stage" {
			f.StringVar(&in.Dir, "dir", "routing", "local artifact directory")
		}
		if name == "build" || name == "diff" {
			f.StringVar(&in.Base, "base", "", "local base release digest (omit for first release)")
		}
		if name != "build" && name != "status" {
			f.StringVar(&req.Digest, "digest", "", "reviewed target release SHA-256")
		}
		if name == "activate" || name == "rollback" || name == "build" {
			f.StringArrayVar(&req.Remove, "remove", nil, "explicitly removed service (repeatable)")
			f.BoolVar(&req.Empty, "empty", false, "explicitly withdraw this entire namespace")
		}
		var role string
		switch name {
		case "build":
			cmd.Short = "Build an immutable local release, preserving unchanged base services"
			f.StringArrayVar(&sources, "capability", nil, "bootstrap.json=capability.json for each new or replaced service (repeatable)")
			f.StringArrayVar(&in.Allow, "allow", nil, "service=/package.Service/Method (repeatable)")
			f.StringArrayVar(&in.Expose, "expose", nil, "service=host GRPC /pkg.Service/Method or service=host VERB /path [FullMethod] (repeatable)")
			f.StringVar(&in.DescriptorRef, "descriptor-ref", "", "versioned s3://bucket/namespace/version.pb")
			f.StringVar(&in.DescriptorSHA256, "descriptor-sha256", "", "reviewed descriptor SHA-256")
		case "validate":
			cmd.Short = "Verify the local release and all referenced capabilities"
		case "diff":
			cmd.Short = "Show changed bindings, digests and exact method grants"
		case "stage":
			cmd.Short = "Create and read back immutable Consul objects"
			role = "STAGE"
		case "status":
			cmd.Short = "Verify the current pointer, history and referenced artifacts"
			role = "READ"
		case "activate", "rollback":
			role = "ACTIVATE"
			f.StringVar(&sidecar, "sidecar-config", "", "reviewed sidecar-agent bootstrap JSON")
			f.StringVar(&gateway, "gateway-config", "", "reviewed api-gateway bootstrap JSON")
			cmd.Short = "Select a staged release with conditional generation and index"
			f.Uint64Var(&req.Generation, "expect-generation", 0, "reviewed active generation (0 for initial creation)")
			f.Uint64Var(&req.Index, "expect-index", 0, "reviewed active ModifyIndex (0 for initial creation)")
			if name == "rollback" {
				cmd.Short = "Reselect an earlier committed digest at a higher generation"
				f.Uint64Var(&req.RollbackTo, "to-generation", 0, "earlier generation matching --digest")
			}
		}
		if role == "ACTIVATE" {
			cmd.Short += " (requires joint CLI bundle)"
		}
		if role != "" {
			f.StringVar(&dc, "datacenter", "", "Consul datacenter (defaults to deployment for activation)")
			f.StringVar(&addr, "consul", "", "Consul origin, requires FIREFLY_ROUTING_"+role+"_TOKEN")
		}
		cmd.RunE = func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			out := cmd.OutOrStdout()
			in.Scope = scope
			if in.Dir != "" {
				in.Dir = local(in.Dir)
			}
			if name != "build" && name != "status" && !routing.ValidDigest(req.Digest) {
				return errors.New("require --digest with a lowercase SHA-256")
			}
			if name == "build" {
				in.Empty = req.Empty
				in.Remove = req.Remove
				in.Capabilities = nil
				for _, pair := range sources {
					config, file, ok := strings.Cut(pair, "=")
					if !ok || config == "" || file == "" {
						return errors.New("expected --capability bootstrap.json=capability.json")
					}
					in.Capabilities = append(in.Capabilities, release.Source{
						Bootstrap:  local(config),
						Capability: local(file),
					})
				}
				digest, err := release.Build(in)
				if err != nil {
					return err
				}
				_, err = fmt.Fprintln(out, digest)
				return err
			}
			if name == "validate" || name == "diff" {
				b, err := release.Load(in.Dir, scope, req.Digest)
				if err != nil {
					return err
				}
				if name == "diff" {
					var base release.Bundle
					if in.Base != "" {
						base, err = release.Load(in.Dir, scope, in.Base)
						if err != nil {
							return err
						}
					}
					return json.NewEncoder(out).Encode(release.Diff(base.Release, b.Release))
				}
				return json.NewEncoder(out).Encode(b.Release)
			}
			if role == "ACTIVATE" && (!f.Changed("expect-generation") || !f.Changed("expect-index") || name == "rollback" && req.RollbackTo == 0) {
				return errors.New("explicit --expect-generation and --expect-index required, rollback also requires --to-generation > 0")
			}
			store, err := release.NewConsul(addr, os.Getenv("FIREFLY_ROUTING_"+role+"_TOKEN"))
			if err != nil {
				return err
			}
			if dc != "" && !routing.ValidSegment(dc) {
				return errors.New("invalid --datacenter")
			}
			store.Datacenter = dc
			pub := release.Publisher{
				Store: store,
				Scope: scope,
			}
			if role == "ACTIVATE" {
				if sidecar == "" || gateway == "" {
					return errors.New("require --sidecar-config and --gateway-config")
				}
				tmp, err := os.MkdirTemp("", "firefly-preflight-*")
				if err != nil {
					return err
				}
				defer os.RemoveAll(tmp)
				pub.Compilers, err = release.NewCompilers(ctx, tmp, local(sidecar), local(gateway), scope)
				if err != nil {
					return err
				}
				actual := pub.Compilers.Deployment().Gateway.Datacenter
				if dc != "" && dc != actual {
					return errors.New("--datacenter disagrees with deployment")
				}
				store.Datacenter = actual
			}
			if name == "stage" {
				if err = pub.Stage(ctx, in.Dir, req.Digest); err != nil {
					return err
				}
				_, err = fmt.Fprintln(out, req.Digest)
				return err
			}
			var state release.State
			if name == "status" {
				state, err = pub.Status(ctx)
			} else {
				state, err = pub.Activate(ctx, req)
			}
			if err != nil {
				return err
			}
			return json.NewEncoder(out).Encode(state)
		}
		root.AddCommand(cmd)
	}
	return root
}
