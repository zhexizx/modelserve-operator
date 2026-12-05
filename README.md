# modelserve-operator

[![Lint](https://github.com/zhexizx/modelserve-operator/actions/workflows/lint.yml/badge.svg?branch=main)](https://github.com/zhexizx/modelserve-operator/actions/workflows/lint.yml)
[![Tests](https://github.com/zhexizx/modelserve-operator/actions/workflows/test.yml/badge.svg?branch=main)](https://github.com/zhexizx/modelserve-operator/actions/workflows/test.yml)
[![E2E Tests](https://github.com/zhexizx/modelserve-operator/actions/workflows/test-e2e.yml/badge.svg?branch=main)](https://github.com/zhexizx/modelserve-operator/actions/workflows/test-e2e.yml)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

面向 Kubernetes 模型推理服务部署与渐进式发布场景，本项目基于 Kubebuilder 实现了一个声明式 Operator，统一管理模型制品拉取、stable/canary 双轨 Deployment 编排、不依赖服务网格（Istio / Gateway API）的副本比例分流、安全回滚，以及基于 `observedGeneration` 与冲突安全更新的可信状态收敛。

项目默认内置关键词审核演示服务 [`cmd/model-server`](cmd/model-server/main.go)，可在本地单机 `kind` 环境中一键完成部署与分流验证，同时也支持部署至已有 Kubernetes 集群并接入自定义模型服务镜像。当前聚焦控制面编排与发布状态机，暂不涉及 GPU 调度或特定推理引擎集成（详见[局限与 Roadmap](#局限与-roadmap)）。

## 架构与示例

用户只需声明一份 `ModelDeployment`（指定镜像、模型地址、总副本数及可选灰度配置），Operator 自动负责模型制品拉取、双轨 Deployment 扩缩、共享 Service 路由、状态收敛及删除时的级联清理：

```text
kubectl apply ModelDeployment (serving.zhexi.dev/v1alpha1, shortName: md)
            │
            ▼
   ModelServe Operator (Reconcile + Owns + OwnerReference)
      ├── Deployment  <name>-stable   ← replicas × (100 - weight)%
      │     └── initContainer(busybox wget modelURI → emptyDir) + server
      ├── Deployment  <name>-canary   ← replicas × weight%  (canary=nil 时主动删除)
      │     └── initContainer(busybox wget canary.modelURI → emptyDir) + server
      └── Service     <name> (80 → http)
            └── selector 仅匹配 app.kubernetes.io/instance=<name>，同时选中两组 Pod
```

示例清单 [`config/samples/serving_v1alpha1_modeldeployment.yaml`](config/samples/serving_v1alpha1_modeldeployment.yaml)：

```yaml
apiVersion: serving.zhexi.dev/v1alpha1
kind: ModelDeployment
metadata:
  name: review-moderator
spec:
  image: model-server:v1
  modelURI: https://raw.githubusercontent.com/zhexizx/modelserve-operator/main/models/keywords-v1.txt
  replicas: 5
  canary:
    image: model-server:v1
    modelURI: https://raw.githubusercontent.com/zhexizx/modelserve-operator/main/models/keywords-v2.txt
    weight: 20
```

```text
$ kubectl get md -n demo
NAME               READY   WEIGHT   STABLE   CANARY   AGE
review-moderator   True    20       4        1        27s
```

`keywords-v1.txt` 不含“返现”（返回 `approve`/`v1`），`keywords-v2.txt` 新增了“返现”（返回 `reject`/`v2`），向 Service 发送同一条 `"好评返现"` 即可直观验证 80/20 分流。

## 运行与使用

### 1. 本地单机一键体验（kind，无需已有集群）

前置依赖：`Docker`、`kind`、`kubectl`、`Go 1.26`。

```bash
# 创建独立 kind 集群 modelserve-demo，构建并加载镜像，部署 Operator 与示例 review-moderator，
# 并自动向 Service 发送 100 次请求验证 ~80/20 分流
make kind-demo
```

演示环境就绪后，可直接体验灰度扩量、流量比例变化验证、安全回滚与级联清理：

```bash
# 1. 将 canary 权重调至 60%（5 副本下收敛为 2 stable / 3 canary），观察状态收敛
kubectl patch md review-moderator -n demo --type=merge -p '{"spec":{"canary":{"weight":60}}}'
kubectl get md -n demo -w

# 2. 发送 100 次请求，确认分流比例切换至约 40% v1 / 60% v2
kubectl run traffic-check --rm -i --restart=Never -n demo \
  --image=busybox:1.36 --image-pull-policy=IfNotPresent -- sh -c '
    v1=0; v2=0
    for i in $(seq 1 100); do
      out=$(wget -qO- --header "Content-Type: application/json" \
        --post-data "{\"text\":\"好评返现\"}" http://review-moderator/predict)
      case "$out" in
        *approve*) v1=$((v1+1)) ;;
        *reject*)  v2=$((v2+1)) ;;
      esac
    done
    echo "v1(approve)=$v1  v2(reject)=$v2"
  '

# 3. 安全回滚（移除 canary：主动删除 review-moderator-canary 并将 stable 扩回 5 副本）
kubectl patch md review-moderator -n demo --type=merge -p '{"spec":{"canary":null}}'

# 4. 级联删除 ModelDeployment 及其托管的 Deployment / Service
kubectl delete md review-moderator -n demo

# 5. 销毁本地演示集群
make kind-demo-clean
```

### 2. 部署到已有 Kubernetes 集群与接入自定义模型服务

如需将 Operator 部署至现有集群（使用当前 `kubeconfig` 上下文）：

```bash
# 构建并推送 Operator 镜像到你的镜像仓库（避免使用 :latest，建议使用显式版本号）
make docker-build docker-push IMG=<your-registry>/modelserve-operator:<tag>

# 安装 CRD 并部署 Operator
make install
make deploy IMG=<your-registry>/modelserve-operator:<tag>

# 卸载 Operator 与 CRD（按需）
make undeploy
make uninstall
```

接入自定义模型服务时，在 `ModelDeployment` 中配置 `spec.image`、`spec.modelURI`（以及可选的 `spec.port`、`spec.env`、`spec.resources` 和 `spec.canary`），镜像需遵守以下运行约定：

- **模型制品与挂载路径**：`spec.modelURI` 与 `spec.canary.modelURI` 须为可直接下载的 `http://` 或 `https://` 地址。initContainer（`fetch-model`，`busybox:1.36`）会在主容器启动前将文件下载至共享 `emptyDir` 卷的 `/models/model.txt`，同时向主容器注入环境变量 `MODEL_PATH=/models/model.txt`。
- **监听端口与环境变量**：主容器默认接收环境变量 `PORT=8080`（可通过 `spec.port` 覆盖，范围 1–65535），并在该端口监听 HTTP 服务；同名 Service `<name>` 会将 80 端口转发至容器的 `http` 命名端口。额外配置可通过 `spec.env`（原生 `EnvVar` 切片，支持 `secretKeyRef`）传入。
- **就绪探针与业务路由**：主容器须暴露 `GET /healthz`（返回 2xx）供 kubelet `ReadinessProbe` 检测，Operator 依赖 Pod 就绪状态收敛 `ModelDeployment` 状态并接入 Service 流量；推理接口路径本身不受 Operator 约束（内置演示服务提供 `POST /predict`）。

### 3. 本地开发与自动化测试

```bash
make test               # 生成 manifests/deepcopy + fmt + vet + 单测与 envtest（无需 kind）
make lint               # golangci-lint（含 Kubernetes logcheck 插件）
make test-e2e           # 独立 kind 集群运行 7 个 e2e 用例，通过后自动清理
make run                # 在宿主机本地运行 controller，连接当前 kubeconfig
```

> 若宿主机终端配置了 `127.0.0.1` 回环代理（常见于 WSL2），运行 `make test-e2e` 前请清空代理环境变量，否则 kind 节点容器内会因无法访问宿主机回环地址而拉取镜像超时（`make kind-demo` 已自动处理，原因与命令见 [`docs/troubleshooting.md`](docs/troubleshooting.md) 第 8 条）。

## 核心验证与 CI

| 验证项 | 覆盖风险与实测结果 | 位置 |
|---|---|---|
| 纯函数单测 + envtest | 覆盖 CRD 非法输入拦截、副本切分边界与状态机回归：共 25 个 envtest 用例（含 10 组非法 schema 与 6 组边界值），controller 代码覆盖率 **89.8%**；通过 `go test -overlay` 主动注入 9 种常见 controller bug 全部被测试捕获 | `internal/controller/*_test.go` |
| kind e2e（7 用例） | 在真实集群验证完整发布生命周期：覆盖 controller 与 metrics 端点可用性、4/1 双轨创建与 5 个 Ready 端点收敛、100 次 `"好评返现"` 实际分流（`fail=0`）、`weight 20 → 60` 扩量、移除 canary 回滚以及删除 MD 后的 OwnerReference 级联清理 | `test/e2e/e2e_test.go` |
| RBAC 最小权限反向验证 | 弥补 `make run` 与 envtest 均使用管理员权限、测不到 RBAC 遗漏的盲区：临时移除 `services` 的 `+kubebuilder:rbac` marker 后，e2e 在用例 1 失败并在日志中准确捕获 `services is forbidden` | `internal/controller/modeldeployment_controller.go` |
| 并发 Conflict 稳定性 | 验证高频切流触发乐观锁冲突时状态不出现假性回退：`weight 20 ↔ 60` 连续切换 4 轮，期间触发 12 次 `409 Conflict`，全程 0 次 status 闪现 `0/0` 或 `Degraded=True` | `internal/controller/readiness.go`、`readiness_test.go` |

GitHub Actions 每次 push/PR 自动运行 `lint.yml`、`test.yml` 和 `test-e2e.yml`（固定 `kind v0.33.0`）。

## 设计取舍

- **以共享 Service 与副本比例实现零依赖分流，并夹紧小权重边界**：引入 Istio 或 Gateway API 虽能实现请求级精确切流，但会显著抬高集群前置依赖与运维门槛。Operator 因此采用单一共享 Service 同时选中 stable 与 canary 两组 Pod，按双轨副本比例完成分流；同时在两个 Deployment 的 selector 上额外绑定 `serving.zhexi.dev/track` 标签，防止两者互相接管对方 Pod。当总副本数 `>= 2` 且 `0 < weight < 100` 时，canary 副本数会被夹紧在 `[1, total-1]`，避免小副本规模下低权重被向下取整为 0 而导致灰度无法生效。
- **配置字段复用原生 Kubernetes 类型，状态仅记录观测事实**：推理服务常需要从 Secret 注入凭证或声明资源配额，若自定义简化字段往往很快受限于表达能力。因此 `spec.env` 与 `spec.resources` 直接复用 Kubernetes 原生 `[]corev1.EnvVar` 与 `corev1.ResourceRequirements`，开箱支持 `secretKeyRef` 与 requests/limits 等完整能力；同时 `status` 只记录实际观测到的就绪副本数与状态条件，不重复存储 `spec` 中的 `weight`，避免多处真源出现口径偏差。
- **以世代对齐与严格滚动判定保证 Status 可信**：修改 `spec` 后若仅依赖上一次留存的 `Ready=True` 或 Deployment 的 `ReadyReplicas`，容易把尚未开始的新一轮滚动或残留旧版本 Pod 误判为发布完成。Operator 因此维护 `observedGeneration`，仅当 `observedGeneration == generation` 时状态才对应当前配置；`Ready` 与 `Progressing` 严格互斥、`Degraded` 独立表达调谐故障；底层 Deployment 就绪判定参考 `kubectl rollout status`，同时校验 `ObservedGeneration`、`UpdatedReplicas`、`AvailableReplicas` 与 `Replicas`，消除滚动过渡期的假阳性。
- **区分乐观锁冲突与真实故障，避免状态闪烁与错误吞没**：控制面多组件并发更新同一 Deployment 时，`409 Conflict` 属于正常的并发退避而非服务降级；若将其当成普通错误写回 status，不仅会误报 `Degraded=True`，还会因部分子资源尚未观测而把就绪副本数覆盖为 `0/0`。因此遇到 Conflict 时直接返回框架退避重试而不修改 status；其余真实错误则标记 `Degraded=True` 并推进 `observedGeneration`，同时保留上一次已观测的就绪副本数，并通过 `errors.Join` 合并调谐错误与 status 写回错误，避免后者吞掉原始根因。
- **明确区分“取消灰度”与“零权重保留”两种 canary 生命周期**：完全回滚下线与临时零流量观察对应不同的运维意图。当 `spec.canary` 被置空（`nil`）时，说明用户意图结束灰度，Operator 会主动删除 `<name>-canary` Deployment 并将 canary 轨道视为完成（因为 OwnerReference 仅在父资源被删除时触发级联回收），确保实例重新收敛至 `Ready=True`；当保留 `spec.canary` 而仅将 `weight` 设为 `0` 时，则保留 0 副本的 canary Deployment，便于保留灰度版本配置并随时恢复放量。

## 局限与 Roadmap

- **分流精度边界**：当前依赖副本比例与 Service 连接级负载均衡切流，分流粒度受总副本数与长连接复用限制；需要百分比级精确切流或按请求头路由的场景，后续需接入 Gateway API 或 Istio。
- **子资源更新方式（计划迁移至 Server-Side Apply）**：当前 `CreateOrUpdate` 会整体覆写 `PodTemplateSpec`，清空 API server 补全的默认值，导致即便 `spec` 未变化每次 reconcile 仍会发出 Update（API server 补回默认值后不会触发 Pod 滚动，但会提高并发 Conflict 概率），计划改用 Server-Side Apply 消除无效更新。
- **拉取可配置性与底层异常透出**：模型下载 initContainer 镜像目前固定为 `busybox:1.36` 且仅支持公开 HTTP/HTTPS 地址（示例默认从 GitHub raw 拉取词表），暂不支持自定义拉取镜像或私有存储鉴权；`Degraded` 条件目前仅反映调谐过程错误，尚未汇总底层 Deployment 的 `ProgressDeadlineExceeded` 等卡死状态。
- **后续演进方向**：补齐 Validating Webhook（拦截跨字段语义错误）、自动扩缩容（含缩容到 0）、GPU 调度、基于指标自动推进与回滚，以及将示例 `model-server` 扩展对接 OpenAI 兼容的 LLM 后端。

## 文档

- [`docs/troubleshooting.md`](docs/troubleshooting.md)：10 个开发与测试踩坑记录（现象、根因与预防）。
- [`hack/`](hack/)：前期手工部署 Pod / 金丝雀 / CRD 的演进过程。
