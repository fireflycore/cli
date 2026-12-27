# Firefly CLI

Firefly CLI v0.2.0 提供服务创建、项目检查、Proto 描述文件构建与版本化上传，以及 v2 路由清单的构建、审批复核和发布。升级时先阅读下方安装说明。旧版独立 descriptor 指针和发布命令已移除。

## 安装与核验

| 使用场景 | 获取方式 | 能力 |
| --- | --- | --- |
| 创建项目、构建制品与预置 | [CLI 发行页](https://github.com/fireflycore/cli/releases) 的 `cli-v…` 压缩包 | 包含 `firefly`。可使用 `create`、`project`、`descriptor` 及 `release build/validate/diff/stage/status` |
| 激活与回退 | 从三个同级仓库构建的 `firefly-control-plane-v…` 联合包 | 额外包含两个控制面的预检程序。只有同批构建的联合包能执行 `release activate/rollback` |

公开工作流只构建单程序版。它在五个平台的包全部解压、校验成功后上传压缩包与同名 `.sha256` 文件。单程序版及直接 `go install` 的构建均未绑定预检程序，即使复制两个程序到同一目录也不能切换路由。

Linux 和 macOS 使用 tar.gz，Windows amd64 使用 zip。先在下载目录执行 `shasum -a 256 -c <压缩包名>.sha256`。解压至新的可信目录，在该目录执行 `shasum -a 256 -c SHA256SUMS`，再核对 `./firefly --version`。通过 `go install` 安装时，版本取自 Go 模块的构建信息。Windows 下程序名带 `.exe` 后缀。将整个目录加入 PATH。联合包中的 CLI 从自身真实目录加载预检程序，执行描述和编译前分别核对内嵌 SHA-256。缺失或混装会阻止切换。

### 构建联合包

使用 Go 1.27.3、Bash、Git、shasum、tar、zip 和 unzip。需要两端源码的读取权限。将 `cli`、`sidecar-agent` 和 `api-gateway` 放在同一父目录，检出本版 CLI 和 [release.lock](release.lock) 指定的两个标签，从 CLI 仓库执行以下命令。

```bash
export GOWORK=off
go test -race ./...
bash scripts/package.sh --sources
bash scripts/package.sh v0.2.0 "$(go env GOHOSTOS)" "$(go env GOHOSTARCH)"
cd dist/firefly-control-plane
shasum -a 256 -c *.sha256
```

正式构建核对标签、干净工作树、控制面编译输入摘要与公共契约模块校验和。每包的 SOURCES 记录参与编译的仓库提交、工作树状态和源码摘要。控制面源码更新后须复核 `--sources` 的输出并更新锁文件。用 `dev` 替换版本号可进行本地开发验证，仍会检查两端源码摘要。只构建单程序版时将 `--standalone` 放在版本号之前，产物位于 `dist/cli`。

## 创建服务

`firefly create sample --module example.org/demo-api --app-id orders-app --service orders` 允许目录、Go 模块、应用和服务使用不同名称。压缩包默认使用 release.lock 中的 go-layout v0.5.0，配套生成器为 protoc-gen-gateway-manifest v0.1.0。单仓源码构建默认使用 latest，可用 `--template-version v0.5.0` 明确指定。创建命令先在临时目录将服务身份写入 `conf/bootstrap.json`，检查唯一的聚合插件与空摘要配置后才生成项目目录。旧模板会被拒绝。构建后须从可信发布配置独立下发摘要。

## 项目与 descriptor

`firefly create` 创建服务模板。进入项目根目录后，`firefly project init` 生成 `.firefly/project.yaml`，`project info` 和 `project check` 用于检查本地项目。默认项目类型为 `service`。服务初始化优先采用显式参数，再读取启动文件的 `service.name`、`app.id`、`service.namespace`。缺少对应字段时依次回退到目录名、服务名和 `lhdht`。身份冲突和缺失字段都会显示在 `project info` 中。自动化使用 `project check`，身份冲突或字段格式错误时返回非零状态，字段缺失时给出提醒。业务服务项目不写入 `descriptor` 或 `s3` 配置块。服务侧检查 `dep/protobuf/gen/capability.json` 是否存在，完整内容校验由发布工具和 SDK 执行。

```yaml
project:
  type: proto
```

项目类型不要写成 `proto_repo`。`proto.repo` 的值也可用作模板变量 `proto_repo`，这里的 `proto_repo` 是来源元数据字段，不是 project type。`descriptor build/push` 都要求当前项目为 `project.type: proto`。

```bash
firefly project init --type proto --namespace demo --proto-version v1.0.0 \
  --proto-repo example/proto --proto-source . --s3-bucket descriptors
firefly descriptor build
firefly descriptor push --dry-run
```

确认预览的引用和 SHA-256 后，用独立的构建身份运行 `firefly descriptor push`。默认本地文件为 `dep/protobuf/gen/demo/v1.0.0.pb`，远端键为 `demo/v1.0.0.pb`。桶和存储端点按命令行参数、`FIREFLY_S3_BUCKET` 或 `FIREFLY_S3_ENDPOINT`、项目配置的顺序取值。凭证可用 AWS SDK 默认链或 STS。上传附带 `If-None-Match: *` 和 SHA-256，需验证目标存储支持条件创建及校验和。已有对象应单独比对，禁止覆盖。旧的 `descriptor publish`、current 副本和独立 Consul 指针已移除。旧项目中的 current 模板和 descriptor Consul 设置不再参与解析，应在迁移时移除。

## 本地构建与复核

下面的 Bash 示例假定命令已加入 PATH，工作目录下的 `authz/` 和 `orders/` 各有一份目标环境的 `bootstrap.json` 和随构建交付的 `capability.json`。每组 `--capability` 用等号配对这两个路径，均相对当前目录解析，也可传绝对路径。构建不读取 Consul 凭证。授权上游使用显式纯端点能力。HTTP 映射不自动授权，未列出的内部方法不获批。

```bash
scope=(--env dev --cluster cluster-a --namespace demo)
a=$(firefly release build "${scope[@]}" \
  --capability authz/bootstrap.json=authz/capability.json --capability orders/bootstrap.json=orders/capability.json \
  --allow orders=/shop.v1.Order/Read)
firefly release validate "${scope[@]}" --digest "$a"
firefly release diff "${scope[@]}" --digest "$a"
b=$(firefly release build "${scope[@]}" --base "$a" \
  --capability orders/bootstrap.json=orders/capability.json --allow orders=/shop.v1.Order/Read \
  --allow orders=/shop.v1.Order/Create)
firefly release diff "${scope[@]}" --base "$a" --digest "$b"
```

发布时核对 `app.env`、`service.namespace` 与目标范围。服务身份取自 `app.id`、`service.name`、`service.type`、`service.namespace`、`service.cluster_domain` 和 `service.port`，请提供完整生效值。协议取自构建能力。可传只含这些字段和环境的配置副本，发布包不包含应用密钥。

**部署时取对应服务的摘要。** `build` 输出整份清单的摘要。执行 `validate`，按 `services[].binding.service_name` 找到该服务，将同一项的 `capability_digest` 通过部署配置独立下发给 `sidecar_agent.capability_digest`。`capability.sha256` 只校验构建文件。更换服务身份需要重新构建发布清单，原始能力文件可复用。

默认输出到 `routing/{capabilities,releases}/<sha256>`。使用 `--dir` 自定义目录。单对象上限 512 KiB。构建输出清单摘要，保留完整制品供复核与回退。输入需来自可信构建，复核时对照独立保存的绑定与摘要。重复构建只接受逐字节相同的内容。以当前已核实的清单为 `--base`，未改服务原样保留。替换某项时重新列出它的全部授权。删除服务在构建和切换时均需逐项指定 `--remove`，整组撤销均用 `--empty`。若预置的清单与当前清单相比删除了服务，切换时也必须确认完整删除列表。

## 外部入口审批

以下示例从上文的 `a` 派生独立候选，`orders` 的内部调用仍只允许 Read。`DESCRIPTOR_SHA256` 取自已复核的版本化对象。若只开放转码，删去原生 gRPC 那一行。

```bash
entry=$(firefly release build "${scope[@]}" --base "$a" \
  --capability orders/bootstrap.json=orders/capability.json --allow orders=/shop.v1.Order/Read \
  --expose 'orders=orders.test GRPC /shop.v1.Order/Read' \
  --expose 'orders=orders.test GET /orders/{id} /shop.v1.Order/Read' \
  --descriptor-ref s3://descriptors/demo/v1.0.0.pb \
  --descriptor-sha256 "$DESCRIPTOR_SHA256")
firefly release validate "${scope[@]}" --digest "$entry"
firefly release diff "${scope[@]}" --base "$a" --digest "$entry"
```

- `--expose` 可重复。原生 HTTP 使用 `'web=web.test POST /events'`，仅允许静态路径。每项须匹配本次提供的能力。使用小写精确域名，不带端口或通配符。
- 替换服务时重列全部内部与外部审批。仍有转码时沿用基线对象或成对指定新引用和摘要，最后一条转码撤下后自动移除引用。`diff` 按受影响服务展示对象变化。
- 本地校验覆盖清单、能力、对象引用与摘要格式。激活和回退还要执行[双端联合预检](#双端联合预检)。生产权限、历史保护和旧代理撤权由部署侧核实。

## 预置、激活和回退

所有远端命令要求显式 `--consul`，只允许 HTTPS 或数字回环地址的 HTTP。每一步在独立进程中注入相应令牌，禁止共用实例登记凭证。目标根键为 `firefly/routing/v2/{env}/{cluster}/{namespace}/`。

| 操作 | 环境变量 | 所需访问范围 |
| --- | --- | --- |
| stage | `FIREFLY_ROUTING_STAGE_TOKEN` | 能力和清单的读取、条件创建 |
| status | `FIREFLY_ROUTING_READ_TOKEN` | 只读指针、历史和完整制品 |
| activate、rollback | `FIREFLY_ROUTING_ACTIVATE_TOKEN` | 读取两端订阅范围内的制品、指针、历史和服务健康，事务检查相关指针，仅对目标范围写 active 和 history。转码另需对应 S3 对象的读取权限 |

Consul ACL 和身份发放由部署方配置。变量分开不会自动授予或隔离权限。普通 KV 写权限无法限制为只能 CAS，需另行保护历史及制品免遭改写。例子中的 `CONSUL_ORIGIN` 由部署方提供。各条命令分步执行，在每次切换前复核差异与目标范围。

```bash
remote=("${scope[@]}" --consul "$CONSUL_ORIGIN" --datacenter dc1)
firefly release stage "${remote[@]}" --digest "$a"
firefly release status "${remote[@]}"
```

### 双端联合预检

`SIDECAR_BOOTSTRAP` 和 `GATEWAY_BOOTSTRAP` 分别指向经部署方复核的 sidecar-agent 与 api-gateway 的 bootstrap JSON。上面的样本要求两者的环境为 `dev`、集群为 `cluster-a`、数据中心为 `dc1`，均订阅 `demo`，两端均设置 `ext_authz.service_name=authz` 和 `ext_authz.service_namespace=demo`。样本中的授权应用 `authz-app` 和逻辑端口 `9091` 来自已核验的发布绑定。两端的 `ext_authz` 均不填写 `app_id` 或 `service_port`。仓库中的生产示例配置与这些样本不同。用显式 `--consul` 指定发布入口，核对其对应同一 Consul 集群。激活和回退从两份配置取得数据中心，若另传 `--datacenter` 必须一致。预置和状态查询省略此参数时使用所连接 Agent 的数据中心。

1. 两端分别解析配置副本。环境、集群、数据中心、授权服务名称和命名空间必须一致。订阅范围可以不同，目标的内部和外部审批必须分别有对应的订阅方。一次切换使用一对配置，需提前核对整组部署的实际订阅范围。
2. 新服务、能力或转码对象变更、扩大授权时，读取订阅并集内各生效清单和能力。所有转码文件从版本化 S3 引用读取，使用 AWS 默认凭证链、`AWS_REGION` 或 `AWS_DEFAULT_REGION`、`FIREFLY_S3_ENDPOINT` 和 `FIREFLY_S3_FORCE_PATH_STYLE`。每个文件最多 100 MiB，逐个核对 SHA-256。网关再读同一临时文件并检查 protobuf 依赖、方法、注解和模板。
3. 两个离线程序分别编译同一份输入，检查实际的 LDS、RDS、CDS 和 EDS。CLI 校验回执身份和输入摘要。子进程不继承发布凭证。转码文件独立存放，其余联合输入的 JSON 上限为 64 MiB。每次编译限时 30 秒。
4. 新增或变更的目标和授权上游需要匹配身份、逻辑端口、摘要、TCP 和代次租约。编译后确认每组至少一个相同实例仍合格。未改服务允许空端点，读取失败、ACL 过滤等不能证明完整性的情况会阻止扩权。健康查询和指针事务之间仍有时间窗口。
5. 同能力且只收窄审批或删除服务时，仅编译目标清单，无需对端命名空间、旧对象或健康实例。目标仍引用的能力和转码文件必须通过校验。空清单关闭整个目标范围。回退按与当前清单的实际差异执行同样的判断。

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
