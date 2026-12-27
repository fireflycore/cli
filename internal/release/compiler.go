package release

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/fireflycore/go-control-contract/preflight"
	"github.com/fireflycore/go-control-contract/routing"
)

var (
	// SidecarSHA256 由打包过程绑定同批 Sidecar 预检程序。
	SidecarSHA256 string
	// GatewaySHA256 由打包过程绑定同批网关预检程序。
	GatewaySHA256 string
)

// compilerPath 只使用 CLI 的真实安装目录，Windows 也使用完整文件名。
func compilerPath(exe, plane, goos string) string {
	name := "firefly-" + plane + "-preflight"
	if goos == "windows" {
		name += ".exe"
	}
	return filepath.Join(filepath.Dir(exe), name)
}

// verifyProgram 在每次描述或编译前核对联合包内的预检程序。
func verifyProgram(path, expected string) error {
	if !routing.ValidDigest(expected) {
		return errors.New("missing or invalid preflight checksum")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	digest := sha256.New()
	if _, err = io.Copy(digest, file); err != nil {
		return err
	}
	if fmt.Sprintf("%x", digest.Sum(nil)) != expected {
		return fmt.Errorf("preflight binary checksum mismatch: %s", filepath.Base(path))
	}
	return nil
}

// 两端预检程序随发布工具部署在同一目录。
// 禁止通过项目目录、发布清单或 PATH 选择可执行文件。
type Compilers struct {
	// 由两端程序读取实际配置后返回的部署范围。
	plan preflight.Plan
	// 负责校验内部服务路由的预检程序。
	sidecar compiler
	// 负责校验外部入口路由的预检程序。
	gateway compiler
}

// compiler 描述单个离线编译器及其本次使用的配置。
type compiler struct {
	// 预检回执必须匹配的控制面角色。
	plane string
	// 与发布程序同目录的可执行文件路径。
	program string
	// 联合打包时绑定的程序摘要。
	checksum string
	// 仅本轮编译可读的配置副本。
	config string
}

// NewCompilers 固定两端预检程序和启动配置副本，先核对部署范围。
func NewCompilers(ctx context.Context, dir, sidecar, gateway string, target routing.Scope) (*Compilers, error) {
	if !routing.ValidDigest(SidecarSHA256) || !routing.ValidDigest(GatewaySHA256) {
		return nil, errors.New("activate and rollback require the joint CLI bundle with both preflight checksums")
	}
	if sidecar == "" || gateway == "" {
		return nil, errors.New("require --sidecar-config and --gateway-config")
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return nil, err
	}
	load := func(plane, src, checksum string) (compiler, preflight.Deployment, error) {
		raw, err := readFile(src)
		if err != nil {
			return compiler{}, preflight.Deployment{}, err
		}
		c := compiler{
			plane:    plane,
			program:  compilerPath(exe, plane, runtime.GOOS),
			checksum: checksum,
			config:   filepath.Join(dir, plane+".json"),
		}
		if err = os.WriteFile(c.config, raw, 0600); err != nil {
			return compiler{}, preflight.Deployment{}, err
		}
		reply, err := c.run(ctx, nil)
		return c, reply.Deployment, err
	}
	c := new(Compilers)
	c.sidecar, c.plan.Sidecar, err = load(preflight.Sidecar, sidecar, SidecarSHA256)
	if err != nil {
		return nil, err
	}
	c.gateway, c.plan.Gateway, err = load(preflight.Gateway, gateway, GatewaySHA256)
	if err != nil {
		return nil, err
	}
	return c, c.plan.Validate(target)
}

// run 以受限环境执行预检程序，解析并核对角色回执。
func (c compiler) run(ctx context.Context, raw []byte) (preflight.Reply, error) {
	action := preflight.ActionDescribe
	digest := ""
	if raw != nil {
		action = preflight.ActionCompile
		digest = routing.Digest(raw)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := verifyProgram(c.program, c.checksum); err != nil {
		return preflight.Reply{}, err
	}
	cmd := exec.CommandContext(ctx, c.program, action, c.config)
	cmd.Dir = filepath.Dir(c.config)
	cmd.Env = []string{}
	cmd.Stdin = bytes.NewReader(raw)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return preflight.Reply{}, fmt.Errorf("%s preflight %s: %w: %s", c.plane, action, err, bytes.TrimSpace(stderr.Bytes()))
	}
	var r preflight.Reply
	if err = json.Unmarshal(out, &r); err != nil || r.Plane != c.plane || r.Digest != digest {
		return preflight.Reply{}, fmt.Errorf("invalid %s preflight receipt", c.plane)
	}
	return r, nil
}

// Deployment 返回用于本轮联合预检的两端部署参数。
func (c *Compilers) Deployment() preflight.Plan { return c.plan }

// Compile 向两端提交相同字节并逐一核验回执摘要。
func (c *Compilers) Compile(ctx context.Context, in preflight.Input) error {
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	if len(raw) > preflight.MaxInput {
		return errors.New("preflight input too large")
	}
	for _, check := range []struct {
		// 本轮执行的预检程序。
		cmd compiler
		// 启动预检时读取的部署范围，用于核对本次编译回执。
		deployment preflight.Deployment
	}{
		{
			cmd:        c.sidecar,
			deployment: c.plan.Sidecar,
		},
		{
			cmd:        c.gateway,
			deployment: c.plan.Gateway,
		},
	} {
		r, err := check.cmd.run(ctx, raw)
		if err != nil {
			return err
		}
		if !r.Deployment.Equal(check.deployment) {
			return fmt.Errorf("%s deployment changed", r.Plane)
		}
	}
	return nil
}
