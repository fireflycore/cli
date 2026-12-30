# Firefly CLI

Firefly CLI 提供服务创建、项目检查、完整 Descriptor 构建与版本化上传，以及 Consul 协议指针更新。本版采用实例方法登记，使用 [release.lock](release.lock) 固定配套控制面与模板。旧版发行包不适用下列新命令。

## 安装与核验

| 使用场景 | 获取方式 | 能力 |
| --- | --- | --- |
| 创建项目、构建制品与预置 | [CLI 发行页](https://github.com/fireflycore/cli/releases) 的 `cli-v…` 压缩包 | 包含 `firefly`。可使用 `create`、`project`、`descriptor` 及 `release build/validate/diff/stage/status` |
| 兼容范围的激活与回退 | 从三个同级仓库构建的 `firefly-control-plane-v…` 联合包 | 额外包含两个控制面的预检程序。只有同批构建的联合包能执行 `release activate/rollback` |

公开工作流只构建单程序版。它在五个平台的包全部解压、校验成功后上传压缩包与同名 `.sha256` 文件。单程序版及直接 `go install` 的构建均未绑定预检程序，即使复制两个程序到同一目录也不能切换路由。

Linux 和 macOS 使用 tar.gz，Windows amd64 使用 zip。先在下载目录执行 `shasum -a 256 -c <压缩包名>.sha256`。解压至新的可信目录，在该目录执行 `shasum -a 256 -c SHA256SUMS`，再核对 `./firefly --version`。通过 `go install` 安装时，版本取自 Go 模块的构建信息。Windows 下程序名带 `.exe` 后缀。将整个目录加入 PATH。联合包中的 CLI 从自身真实目录加载预检程序，执行描述和编译前分别核对内嵌 SHA-256。缺失或混装会阻止切换。

### 构建联合包

使用 Go 1.27.3、Bash、Git、shasum、tar、zip 和 unzip。需要两端源码的读取权限。将 `cli`、`sidecar-agent` 和 `api-gateway` 放在同一父目录，检出本版 CLI 和 [release.lock](release.lock) 指定的两个标签，从 CLI 仓库执行以下命令。

```bash
export GOWORK=off
go test -race ./...
bash scripts/package.sh --sources
bash scripts/package.sh "$CLI_VERSION" "$(go env GOHOSTOS)" "$(go env GOHOSTARCH)"
cd dist/firefly-control-plane
shasum -a 256 -c *.sha256
```

正式构建核对标签、干净工作树、控制面编译输入摘要与公共契约模块校验和。每包的 SOURCES 记录参与编译的仓库提交、工作树状态和源码摘要。控制面源码更新后须复核 `--sources` 的输出并更新锁文件。用 `dev` 替换版本号可进行本地开发验证，仍会检查两端源码摘要。只构建单程序版时将 `--standalone` 放在版本号之前，产物位于 `dist/cli`。

## 创建服务

`firefly create sample --module example.org/demo-api --app-id orders-app --service orders` 允许目录、Go 模块、应用和服务使用不同名称。发行版从 `release.lock` 选择配套模板。源码构建可显式指定 `--template-version`。创建命令在临时目录配置身份，拒绝依赖旧清单插件或旧启动字段的模板。

## 项目与 descriptor

`firefly create` 创建服务模板。进入项目根目录后，`firefly project init` 生成 `.firefly/project.yaml`，`project info` 和 `project check` 用于检查本地项目。默认项目类型为 `service`。服务初始化优先采用显式参数，再读取启动文件的 `service.name`、`app.id`、`service.namespace`。缺少对应字段时依次回退到目录名、服务名和 `lhdht`。身份冲突和缺失字段都会显示在 `project info` 中。自动化使用 `project check`，身份冲突或字段格式错误时返回非零状态，字段缺失时给出提醒。业务服务项目不写入 `descriptor` 或 `s3` 配置块。服务的清单插件按 Proto 包范围生成同包 Go 代码。SDK 只登记服务端实际注册的方法。

```yaml
project:
  type: proto
```

项目类型不要写成 `proto_repo`。`proto.repo` 的值也可用作模板变量 `proto_repo`，这里的 `proto_repo` 是来源元数据字段，不是 project type。`descriptor build/push` 都要求当前项目为 `project.type: proto`。

```bash
firefly project init --type proto --namespace demo --proto-version v0.0.1 \
  --proto-repo example/proto --proto-source . --s3-bucket descriptors
firefly descriptor build
firefly descriptor push --dry-run
```

确认预览的引用和 SHA-256 后，用独立的构建身份运行 `firefly descriptor push`。默认本地文件为 `dep/protobuf/gen/demo/v0.0.1.pb`，远端键为 `demo/v0.0.1.pb`。桶和存储端点按命令行参数、`FIREFLY_S3_BUCKET` 或 `FIREFLY_S3_ENDPOINT`、项目配置的顺序取值。凭证可用 AWS SDK 默认链或 STS。上传附带 `If-None-Match: *` 和 SHA-256，需验证目标存储支持条件创建及校验和。已有对象应单独比对，禁止覆盖。需要同时更新 Consul 协议引用时使用下方发布命令。

## 发布转码协议

新命名空间从 `v0.0.1` 开始，后续只将末位加一。已有命名空间沿用当前主次版本，例如 `v0.2.16` 的下一版为 `v0.2.17`。版本必须带 `v` 前缀，三段数字均不含前导零，不使用预发布或构建后缀。离线预览校验版本格式，实际发布在上传前读取 Consul 核对版本顺序。

```bash
firefly descriptor publish --dry-run
firefly descriptor publish --consul "$CONSUL_HTTP_ADDR"
# 已上传同一份不可变文件时使用
firefly descriptor publish --consul "$CONSUL_HTTP_ADDR" --existing
```

`publish` 检查协议，回读 MinIO 并校验原始摘要，通过 CAS 更新 `{namespace}/api-gateway/descriptor/current`。Consul 地址支持 HTTP 和 HTTPS，可通过 `CONSUL_HTTP_TOKEN` 提供令牌。不会写入可变对象副本或业务路由。已有同版本、同摘要的引用无需重复写入。上传前再次核对目标、版本和文件摘要。预览后文件或目标发生变化时，命令会在写入 MinIO 前退出，可以修正后重试同一版本。

自动范围由业务进程登记服务身份、gRPC 方法和 HTTP 映射，访问授权统一由 Authz 判断。以下 `release` 命令只适用于继续使用 v2 审批清单的兼容范围。

## 本地构建与复核

示例使用两个服务的脱敏身份配置和协议仓产出的一份完整描述文件。`DESCRIPTOR_SHA256` 取自独立复核的发布记录。构建仅访问本地文件，服务端登记或 HTTP 注解均不会自动开放方法。

```bash
scope=(--env dev --cluster cluster-a --namespace demo)
pb=(--descriptor demo/v1.0.0.pb --descriptor-ref s3://descriptors/demo/v1.0.0.pb \
    --descriptor-sha256 "$DESCRIPTOR_SHA256")
a=$(firefly release build "${scope[@]}" "${pb[@]}" \
  --service authz/bootstrap.json --service orders/bootstrap.json \
  --allow orders=/shop.v1.Order/Read)
firefly release validate "${scope[@]}" --digest "$a"
firefly release diff "${scope[@]}" --digest "$a"
b=$(firefly release build "${scope[@]}" "${pb[@]}" --base "$a" \
  --service orders/bootstrap.json --allow orders=/shop.v1.Order/Read \
  --allow orders=/shop.v1.Order/Create)
firefly release diff "${scope[@]}" --base "$a" --digest "$b"
```

身份配置提供 `app.id`、`app.env` 以及 `service` 的 `name`、`namespace`、`type`、`cluster_domain` 和 `port`。顶层 `protocol` 默认是 `grpc`，原生 HTTP 服务需显式设为 `http`。保留完整有效值，移除应用密钥。SDK 计算同一份身份摘要，无须部署注入。

默认输出到 `routing/{bindings,releases}/<sha256>`，单对象上限 512 KiB。`build` 输出发布摘要。`validate` 复核身份规范原文、清单、获批方法签名集合和引用格式。`--base` 保留未变更服务的审批，更新协议时会重新核对所有保留的 RPC。保留完整制品及引用的版本化协议供回退。

## 外部入口审批

以下示例从上文的 `a` 派生独立候选，`orders` 的内部调用仍只允许 Read。`DESCRIPTOR_SHA256` 取自已复核的版本化对象。若只开放转码，删去原生 gRPC 那一行。

```bash
entry=$(firefly release build "${scope[@]}" "${pb[@]}" --base "$a" \
  --service orders/bootstrap.json --allow orders=/shop.v1.Order/Read \
  --expose 'orders=orders.test GRPC /shop.v1.Order/Read' \
  --expose 'orders=orders.test GET /orders/{id} /shop.v1.Order/Read')
firefly release validate "${scope[@]}" --digest "$entry"
firefly release diff "${scope[@]}" --base "$a" --digest "$entry"
```

- `--expose` 可重复。原生 HTTP 使用 `'web=web.test POST /events'`，仅允许静态路径。转码需与协议注解匹配。使用小写精确域名，不带端口或通配符。
- 替换服务时重列全部内部与外部审批。更改授权时提供完整协议文件，版本引用与摘要可沿用基线。`diff` 按受影响服务展示对象变化。
- 本地校验覆盖清单、部署身份、对象引用与摘要格式。激活和回退还要执行[双端联合预检](#双端联合预检)。生产权限、历史保护和旧代理撤权由部署侧核实。

## 预置、激活和回退

下方 `release` 远端命令用 `--consul` 显式指定 HTTP 或 HTTPS 地址，例如 `http://consul.internal:8500`。目标根键为 `firefly/routing/v2/{env}/{cluster}/{namespace}/`。

角色令牌可选。未设置或仅含空白时，CLI 省略 `X-Consul-Token`，由 Consul 按服务端配置决定权限。各命令只读取下表对应的变量，不使用 `CONSUL_HTTP_TOKEN`、其他角色的令牌或实例登记凭证。HTTP 会明文传输请求内容和已配置的令牌，携带令牌或跨不可信网络时建议使用 HTTPS。

| 操作 | 可选令牌环境变量 | 所需访问范围 |
| --- | --- | --- |
| stage | `FIREFLY_ROUTING_STAGE_TOKEN` | 部署身份和清单的读取、条件创建 |
| status | `FIREFLY_ROUTING_READ_TOKEN` | 只读指针、历史和完整制品 |
| activate、rollback | `FIREFLY_ROUTING_ACTIVATE_TOKEN` | 读取两端订阅范围内的制品、指针、历史和服务健康，事务检查相关指针，仅对目标范围写 active 和 history。使用 Descriptor 时另需对应 S3 对象的读取权限 |

Consul ACL 和身份发放由部署方配置。变量分开不会自动授予或隔离权限。普通 KV 写权限无法限制为只能 CAS，需另行保护历史及制品免遭改写。例子中的 `CONSUL_ORIGIN` 由部署方提供。各条命令分步执行，在每次切换前复核差异与目标范围。

```bash
remote=("${scope[@]}" --consul "$CONSUL_ORIGIN" --datacenter dc1)
firefly release stage "${remote[@]}" --digest "$a"
firefly release status "${remote[@]}"
```

### 接续旧版 v2 生效记录

切换前逐个核对两端订阅范围的 `active`、对应历史和制品。没有指针也没有历史时，按首次激活流程操作。已有本版清单时，以实际代次和修改索引更新。

如果旧版非空清单仍在生效，新版会拒绝解析。先通过旧版工具核对完整基线，取得整组撤销授权并关闭流量，再用旧联合包按原范围 `release build --empty`、预置、审核差异并带 `--empty` 条件激活。核对撤销已生效，隔离旧代理，保留历史与旧制品。已是空清单时无需重复撤销。

新版 `release status` 能验证同一份空清单。使用它返回的实际 `generation` 和 `modify_index` 激活新候选。不要用双零重置代次或将旧版非空清单作为回退目标。旧基线缺失、验证失败或没有整组撤销授权时停止切换。

### 双端联合预检

`SIDECAR_BOOTSTRAP` 和 `GATEWAY_BOOTSTRAP` 分别指向经部署方复核的 sidecar-agent 与 api-gateway 的 bootstrap JSON。上面的样本要求两者的环境为 `dev`、集群为 `cluster-a`、数据中心为 `dc1`，均订阅 `demo`，两端均设置 `ext_authz.service_name=authz` 和 `ext_authz.service_namespace=demo`。样本中的授权应用 `authz-app` 和逻辑端口 `9091` 来自已核验的发布绑定。两端的 `ext_authz` 均不填写 `app_id` 或 `service_port`。仓库中的生产示例配置与这些样本不同。用显式 `--consul` 指定发布入口，核对其对应同一 Consul 集群。激活和回退从两份配置取得数据中心，若另传 `--datacenter` 必须一致。预置和状态查询省略此参数时使用所连接 Agent 的数据中心。

1. 两端分别解析配置副本。环境、集群、数据中心、授权服务名称和命名空间必须一致。订阅范围可以不同，目标的内部和外部审批必须分别有对应的订阅方。一次切换使用一对配置，需提前核对整组部署的实际订阅范围。
2. 变更获批方法签名、转码对象或扩大授权时，读取订阅并集内各生效清单和部署身份。所有描述文件从版本化 S3 引用读取，使用 AWS 默认凭证链、`AWS_REGION` 或 `AWS_DEFAULT_REGION`、`FIREFLY_S3_ENDPOINT` 和 `FIREFLY_S3_FORCE_PATH_STYLE`。每个文件最多 100 MiB，逐个核对 SHA-256。两个编译器各自重读同一临时文件并检查 protobuf 依赖、方法、注解和模板。
3. 两个离线程序分别编译同一份输入，检查实际的 LDS、RDS、CDS 和 EDS。CLI 校验回执身份和输入摘要。子进程不继承发布凭证。转码文件独立存放，其余联合输入的 JSON 上限为 64 MiB。每次编译限时 30 秒。
4. 新增或变更的目标和授权上游需要匹配身份、逻辑端口、摘要、TCP 和代次租约。业务 RPC 逐方法校验实际注册和签名。编译后确认每组至少一个相同实例仍合格。未改服务允许空端点，读取失败、ACL 过滤等不能证明完整性的情况会阻止扩权。健康查询和指针事务之间仍有时间窗口。
5. 没有引入新投递目标时，仅编译目标清单，无需对端命名空间、旧对象或健康实例。目标仍引用的部署身份和描述文件必须通过校验。空清单关闭整个目标范围。回退按与当前清单的实际差异执行同样的判断。

预置只按摘要创建、回读制品。登记候选，等待 TCP 和同一运行轮次、实例代次的租约均为 passing。仅首次确认范围为空时使用下列零值。

```bash
checks=(--sidecar-config "$SIDECAR_BOOTSTRAP" --gateway-config "$GATEWAY_BOOTSTRAP")
firefly release activate "${remote[@]}" "${checks[@]}" --digest "$a" --expect-generation 0 --expect-index 0
firefly release status "${remote[@]}"
```

预置 B 并确认候选可用。以下 `INDEX_A`、`INDEX_B` 分别来自审核时的 `modify_index`，示例假定中途没有其他切换。回退前核对旧数据、旧端点及授权仍可使用。

```bash
firefly release stage "${remote[@]}" --digest "$b"
firefly release activate "${remote[@]}" "${checks[@]}" --digest "$b" --expect-generation 1 --expect-index "$INDEX_A"
firefly release status "${remote[@]}"
firefly release rollback "${remote[@]}" "${checks[@]}" --digest "$a" --to-generation 1 --expect-generation 2 --expect-index "$INDEX_B"
firefly release status "${remote[@]}"
```

- 预检失败不会写入指针和历史。需要跨命名空间预检时，同一事务还检查每个其他指针的 ModifyIndex 或不存在条件。Consul 单笔事务按 64 项限制，最多覆盖目标和另外 62 个命名空间。
- 每次事务按预期代次与索引切换 `active`，同时条件创建 `history/<generation>`。回退核对历史摘要并产生更高代次。缺少对应历史的早期试验指针不能直接沿用。指针丢失且首代历史仍在时停止。整套历史同时丢失需要外部发布记录与备份恢复。
- 已知冲突须重读、复核并重新审批。结果不确定时只回读确认，失败后先查询，禁止自动补发。撤销使用更高代次的空清单，不删除指针。
- `status` 校验 Consul 指针、对应历史和被引用制品。逐节点 ACK、旧代理隔离、数据兼容和请求结果仍需独立核验。外部审批与 descriptor 引用随清单生效。该命令不下载对象，也不核对代理已应用的内容。
