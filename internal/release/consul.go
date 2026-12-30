package release

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/fireflycore/go-control-contract/routing"
)

// Consul 封装本次发布角色使用的 Consul 连接。
type Consul struct {
	// 发布命令指定的 Consul 地址。
	base string
	// 当前发布角色的可选凭证，空值表示不发送令牌头。
	token string
	// 应与两端预检配置一致的数据中心。
	Datacenter string
	// 禁止重定向的专用 HTTP 客户端。
	client *http.Client
}

// NewConsul 只连接显式指定的 HTTP 或 HTTPS 地址，不通过环境代理或重定向更换目标。
func NewConsul(addr, token string) (*Consul, error) {
	u, err := url.Parse(addr)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		u.ForceQuery || u.RawQuery != "" || strings.Contains(addr, "#") || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("expected an HTTP or HTTPS Consul origin")
	}
	client := &http.Client{
		Timeout:       10 * time.Second,
		Transport:     &http.Transport{},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &Consul{
		base:   strings.TrimSuffix(addr, "/"),
		token:  strings.TrimSpace(token),
		client: client,
	}, nil
}

// call 仅在配置了当前角色的令牌时附加凭证，并限制响应大小。
func (c *Consul) call(ctx context.Context, method, path string, body []byte) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	if c.Datacenter != "" {
		q := req.URL.Query()
		q.Set("dc", c.Datacenter)
		req.URL.RawQuery = q.Encode()
	}
	if c.token != "" {
		req.Header.Set("X-Consul-Token", c.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer res.Body.Close()
	if strings.EqualFold(res.Header.Get("X-Consul-Results-Filtered-By-ACLs"), "true") {
		return nil, 0, errors.New("incomplete Consul response filtered by ACLs")
	}
	if res.StatusCode != http.StatusOK {
		return nil, res.StatusCode, fmt.Errorf("Consul %s %s: HTTP %d", method, path, res.StatusCode)
	}
	// 单次响应最多读取 8 MiB 正文，额外读取一个字节用于识别超限。
	const maxResponse = 8 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err == nil && len(data) > maxResponse {
		err = errors.New("oversized Consul response")
	}
	return data, res.StatusCode, err
}

// Get 一致性读取对象和修改索引。
func (c *Consul) Get(ctx context.Context, key string) ([]byte, uint64, error) {
	raw, code, err := c.call(ctx, http.MethodGet, "/v1/kv/"+key+"?consistent", nil)
	if code == http.StatusNotFound {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	var pairs []struct {
		// 实际返回的键，必须与请求的完整路径相同。
		Key string
		// 由 JSON 解码器从 Base64 还原的对象内容。
		Value []byte
		// 读取时的修改索引，提交事务时用来检查并发变更。
		ModifyIndex uint64
	}
	if err = json.Unmarshal(raw, &pairs); err != nil {
		return nil, 0, err
	}
	if len(pairs) != 1 || pairs[0].Key != key || pairs[0].ModifyIndex == 0 || len(pairs[0].Value) == 0 {
		return nil, 0, fmt.Errorf("invalid KV response for %s", key)
	}
	return pairs[0].Value, pairs[0].ModifyIndex, nil
}

// Create 仅在键不存在时创建不可变对象。
func (c *Consul) Create(ctx context.Context, key string, data []byte) error {
	raw, _, err := c.call(ctx, http.MethodPut, "/v1/kv/"+key+"?cas=0", data)
	if err != nil {
		return err
	}
	switch string(bytes.TrimSpace(raw)) {
	case "true":
		return nil
	case "false":
		return ErrConflict
	default:
		return errors.New("unknown Consul create result")
	}
}

// Commit 在同一事务中核对索引、更新指针并追加历史。
func (c *Consul) Commit(ctx context.Context, active, history string, index uint64, data []byte, peers []Guard) error {
	type kv struct {
		// 写入时执行比较交换，其他命名空间只检查索引或键是否存在。
		Verb string
		// 本项操作对应的生效指针或历史记录键。
		Key string
		// 预期修改索引，创建新键时为零。
		Index uint64
		// 写入的指针内容，只读检查留空。
		Value []byte
	}
	type op struct {
		// Consul 事务中每项键值操作的请求体。
		KV kv
	}
	ops := []op{
		{
			KV: kv{
				Verb:  "cas",
				Key:   active,
				Index: index,
				Value: data,
			},
		},
		{
			KV: kv{
				Verb:  "cas",
				Key:   history,
				Index: 0,
				Value: data,
			},
		},
	}
	for _, peer := range peers {
		verb := "check-index"
		if peer.Index == 0 {
			verb = "check-not-exists"
		}
		ops = append(ops, op{
			KV: kv{
				Verb:  verb,
				Key:   peer.Key,
				Index: peer.Index,
				Value: nil,
			},
		})
	}
	if len(ops) > 64 {
		return errors.New("too many namespaces for one Consul transaction")
	}
	body, err := json.Marshal(ops)
	if err != nil {
		return err
	}
	_, code, err := c.call(ctx, http.MethodPut, "/v1/txn", body)
	if code == http.StatusConflict {
		return ErrConflict
	}
	return err
}

// entry 保留 Consul 健康查询中用于投递判定的字段。
type entry struct {
	// 承载服务实例的 Consul 节点。
	Node struct {
		// 服务未指定独立地址时使用的节点地址。
		Address string
	}
	// Service 保存服务身份、实际监听地址和本次登记的元数据。
	Service struct {
		// 实例在 Consul 中的登记标识。
		Id string `json:"ID"`
		// 用于匹配发布清单的逻辑服务名。
		Service string
		// 服务单独登记的连接地址，允许留空。
		Address string
		// 实例的实际监听端口。
		Port int
		// 服务标签，包含登记时声明的集群。
		Tags []string
		// 服务归属、身份摘要和本轮接管信息。
		Meta map[string]string
	}
	// 同一次查询返回的节点和服务检查。
	Checks []routing.Check
}

// Registrations 按服务名一致性查询当前健康登记。
func (c *Consul) Registrations(ctx context.Context, service string) ([]routing.Registration, error) {
	raw, _, err := c.call(ctx, http.MethodGet, "/v1/health/service/"+service+"?passing=true&consistent", nil)
	if err != nil {
		return nil, err
	}
	var entries []entry
	if err = json.Unmarshal(raw, &entries); err != nil {
		return nil, err
	}
	out := make([]routing.Registration, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.registration())
	}
	return out, nil
}

// registration 将目录响应转换为两端编译器共用的登记证据。
func (e entry) registration() routing.Registration {
	s := e.Service
	return routing.Registration{
		Id:      s.Id,
		Service: s.Service,
		Address: routing.EndpointAddress(s.Address, e.Node.Address),
		Port:    s.Port,
		Meta:    s.Meta,
		Tags:    s.Tags,
		Checks:  e.Checks,
	}
}

// PutDescriptor 仅更新命名空间协议指针。并发更新时保留先成功的一方。
func (c *Consul) PutDescriptor(ctx context.Context, doc routing.DescriptorCurrent, index uint64) error {
	data, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if _, err = routing.ParseDescriptorCurrent(data, doc.Namespace); err != nil {
		return err
	}
	key := routing.DescriptorKey(doc.Namespace)
	result, _, err := c.call(ctx, http.MethodPut, fmt.Sprintf("/v1/kv/%s?cas=%d", key, index), data)
	if err != nil {
		return err
	}
	if string(bytes.TrimSpace(result)) != "true" {
		return errors.New("descriptor pointer changed concurrently")
	}
	actual, _, err := c.Get(ctx, key)
	if err != nil {
		return err
	}
	if !bytes.Equal(actual, data) {
		return errors.New("descriptor pointer readback mismatch")
	}
	return nil
}
