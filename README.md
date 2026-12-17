# BeianLens

> 企业名称补全 + 工信部 ICP 备案查询的独立 Windows 桌面工具。  
> 单文件 exe、零运行时依赖（不需要 Python / OpenCV / 浏览器 / 命令行），
> 覆盖 ICP 批量查询、企业名称补全、内置滑块 OCR、查询/OCR 代理与结果导出。
<img width="1752" height="1188" alt="image" src="https://github.com/user-attachments/assets/229b0828-bb70-479d-8f24-a1850c20c0c0" />

---

## 功能特性

| 能力 | 说明 |
|---|---|
| **ICP 备案批量查询** | 按企业全称查询工信部备案；支持 `网站` / `APP` / `小程序` / `快应用`；自动分页；对 APP/小程序/快应用用 `dataId` 自动补全 `serviceName` |
| **企业名称补全** | RiskBird `newSearch`：输入简称/关键词返回候选全称，默认采用第一个候选，结果表中双击可改选；支持勾选后批量删除不需要的行 |
| **内置滑块 OCR** | 纯 Go 积分图定位算法：默认直接识别，无需启动 OCR 服务；也支持外部 OCR 服务 |
| **查询代理 / OCR 代理** | `proxy{enable,type,host,port,user,pass}` 用于 ICP 查询；`ocr_proxy` 控制 OCR 是否复用同一代理；支持 http / https / socks5 |
| **原生桌面窗口** | 双击即开 WebView2 原生窗口，不弹浏览器/控制台；PerMonitorV2 DPI 感知，高分屏字体清晰 |
| **导出** | ICP 结果 CSV、补全结果 CSV（utf-8-sig，可直接用 Excel 打开）、全部 JSON、全部 Excel（xlsx，纯 Go 生成） |

---

## 快速开始

获取可执行文件（二选一）：

- **下载预编译版**：前往本仓库 **Releases** 下载 `icp-tool.exe`（Windows）或 `icp-tool-darwin-amd64` / `icp-tool-darwin-arm64`（macOS）；
- **自行构建**：按下方“构建与测试”从源码编译。

然后：

1. 运行 `icp-tool.exe` 打开桌面窗口（macOS 版启动本地服务并自动用默认浏览器打开界面）  
   - Windows 依赖系统 WebView2 Runtime（Win10/11 一般自带；缺失时会弹窗提示并自动回退到默认浏览器）
2. 在左侧“参数设置”里填 **RiskBird Cookie**（或点“读取”导入 yaml/json 配置文件）
3. 左侧输入企业简称/全称（一行一个，可“导入文件”）
4. 点击 `① 名称补全` → 右侧出现候选全称（双击某行可改选候选；勾选不需要的行后点工具条“删除选中”可移除）
5. 点击 `② ICP 备案查询` → 右侧“② ICP 备案结果”显示备案记录（只查询保留的补全结果）
6. 右上角“导出”按钮导出 CSV / JSON / Excel

> 只查已知全称时可跳过步骤 4，直接点 `② ICP 备案查询`（会把左侧输入当作全称查询）。  
> 设置保存在可执行文件同目录的 `icp_go_config.json`（已 `.gitignore`），下次打开自动加载。  
> 隐藏参数：`icp-tool.exe -no-open` 只启动本地服务（默认 `http://127.0.0.1:8899`）不弹窗口，供调试/SSH 转发时使用。

---

## 界面说明

```
┌──────────────────────────────────────────────────────────────────────────────┐
│ 顶栏：Logo + 标题 + 状态徽章（● 就绪 / ● 运行中）                              │
├──────────────────────────┬───────────────────────────────────────────────────┤
│ 左列（396px，可滚动）      │ 右列（自适应）                                     │
│ ① 企业名称输入            │ 工具条：① 名称补全 ② ICP备案查询 停止 清空 导出     │
│   导入文件 / 清空 / 数量   │ 结果标签页：① 名称补全 | ② ICP 备案结果             │
│ ② 参数设置                │   — 表格固定列宽，悬浮高亮、状态胶囊、空状态引导     │
│   基础 / 限速重试 / OCR /  │ 底部：进度条 + 状态文字 + 深色日志控制台             │
│   代理（分页切换）         │                                                   │
│ 使用提示                  │                                                   │
└──────────────────────────┴───────────────────────────────────────────────────┘
```

- **候选全称弹窗**：在“① 名称补全”表双击某行弹出候选列表；选中后点“确定采用”（或双击候选行），支持 `Esc` 关闭。
- **删除选中**：在“① 名称补全”表中勾选不需要的行（表头复选框可全选/取消全选），点工具条“删除选中 (N)”并确认即可移除；被删行会从结果状态中删除，**不会参与后续 ICP 备案查询，也不会被导出**，日志区会记录删除数量。
- **空状态**：未查询时表格显示引导文案；失败项以红色胶囊显示错误信息，日志区输出 `[retry x/y]`、`[error]` 等细节。
- **设置自动保存**：点击“保存设置”或每次运行任务前自动保存到 `icp_go_config.json`。

---

## 参数与配置

`参数设置` 分页对应关系：

| 分页 | 项目 | 说明 |
|---|---|---|
| 基础 | 补全间隔（秒） | RiskBird 请求间隔，默认 2s（过小易触发 `operation:too:fast`） |
| 基础 | 每页条数 | 默认 **40** |
| 基础 | 最大页数 | 0 = 不限 |
| 基础 | 并发 | 0 = 自动（`floor(sqrt(初始任务数))`，上限 8） |
| 基础 | 备案类型 | 网站(1) / APP(6) / 小程序(7) / 快应用(8) |
| 限速/重试 | 限速（次/窗口） | 默认 5 |
| 限速/重试 | 窗口（毫秒） | 默认 1000（即 5 req/s） |
| 限速/重试 | 单次重试 | 默认 3（单页查询重试次数） |
| 限速/重试 | 批次重试 | 默认 10（任务级重试次数） |
| 限速/重试 | 超时（秒） | 默认 10 |
| OCR | 识别方式 | 内置识别（默认）/ 外部 OCR 服务 |
| OCR | 服务地址 / 认证头 | 仅外部模式：如 `http://127.0.0.1:1234`，认证头 `Key:Value`（冒号后不留空格） |
| 代理 | 启用 ICP 查询代理 | 类型 http/https/socks5 + Host + Port + 账号/密码（可选） |
| 代理 | OCR 也走该代理 | OCR 请求是否复用同一代理 |
| 代理 | 生效地址预览 | `type://user:pass@host:port`（无账号则 `type://host:port`） |

配置文件 `icp_go_config.json`（可执行文件同目录）：

```json
{
  "riskbird_cookie": "",
  "riskbird_delay": 2,
  "ocr_mode": "builtin",
  "ocr_url": "http://127.0.0.1:1234",
  "ocr_auth": "",
  "service_types": ["1", "6", "7", "8"],
  "page_size": 40,
  "max_pages": 0,
  "rate_max": 5,
  "rate_window_ms": 1000,
  "workers": 0,
  "single_retries": 3,
  "batch_retries": 10,
  "timeout_sec": 10,
  "proxy": { "enable": false, "type": "http", "host": "", "port": "", "user": "", "pass": "" },
  "ocr_proxy": false
}
```

> ⚠️ 该文件包含 **RiskBird Cookie** 与 **代理密码明文**，仅供本机使用，已加入 `.gitignore`，不要提交或外传。

RiskBird 配置文件（界面“读取”按钮）支持：
- JSON：`{"cookie": "..."}` 或 `{"token": "..."}`（token 自动拼成 `token=...; app-device=WEB;`）
- 简单 YAML：包含 `cookie: ...` 或 `token: ...` 行

---

## 代理设置

- 在 `参数设置 → 代理` 中开启“启用 ICP 查询代理”，选择 `http / https / socks5`，填主机、端口、账号密码（可选）
- 开启后，ICP 的全部请求（`/api/auth`、滑块图、`checkImage`、`queryByCondition`、`queryDetailByAppAndMiniId`）都经代理发出
- `OCR 也走该代理` 打开时，外部 OCR 服务的 `/ping` 与识别 POST 也走同一代理；
- 代理 URL 格式：`type://user:pass@host:port`（无账号则为 `type://host:port`）
- SOCKS5 / HTTP / HTTPS 代理由 Go `net/http` 传输原生支持，带账密

---

## 内置 OCR 

### 内置识别（默认）

- 算法：对 `bigImage` 做灰度/饱和度积分图，按亮度(120~245)、饱和度(≤18)、四周边框对比度评分找最匹配 `smallImage` 尺寸的空白区域，再做 ±4 像素局部 refinement，返回 `x0 - 1`。
- 纯 Go 实现（`internal/icp/ocr.go`），无 OpenCV/numpy 依赖；单张耗时约 20ms。
- 失败会自动重取滑块图重试（默认 3 次）。



## 构建与测试

要求 Go 1.21+（开发环境 go1.26.5）+ Windows 下构建桌面窗口。第三方依赖仅有：

- `github.com/jchv/go-webview2`（纯 Go WebView2 封装，内嵌 `WebView2Loader.dll`，无 cgo）
- `github.com/jchv/go-winloader`、`golang.org/x/sys`（间接依赖）

```bash
# 拉取依赖（首次）
go mod download

# 构建 Windows 桌面版（GUI 子系统，不弹控制台；-trimpath 去掉本机路径，-s -w 减小体积）
go build -trimpath -ldflags "-H windowsgui -s -w" -o icp-tool.exe .

# 交叉编译 macOS 版（Intel / Apple Silicon）
GOOS=darwin GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o icp-tool-darwin-amd64 .
GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o icp-tool-darwin-arm64 .

# 运行全部测试
go test ./...
```

> macOS 说明：`go-webview2` 仅支持 Windows，因此 macOS 版基于 `ui_other.go`：启动本地界面服务并自动用默认浏览器打开（功能与 Windows 版一致，但非原生窗口；如需原生 WKWebView 窗口需在 macOS 上用 cgo 构建）。二进制未签名，首次运行需执行 `chmod +x`，如被 Gatekeeper 拦截可右键“打开”或 `xattr -d com.apple.quarantine <文件>`。

测试覆盖（全部离线，本地 mock 服务器）：
- 内置 OCR 求解（合成图 `x=149`）；
- 完整协议流程与调用顺序（auth → getCheckImagePoint → checkImage → queryByCondition，`uuid` 字段、请求头、Token/Sign 缓存）；
- APP 记录的 `serviceInfo` 补全；
- 外部 OCR 模式；
- 403 WAF 退避重试、分页、批量引擎（成功/失败/进度）；
- 令牌桶限速；
- **代理路由**：`ProxyConfig.ToString()` 规则；假代理验证“ICP 必走代理、OCR 代理开关生效”；
- RiskBird 搜索/补全/限流/报错/配置解析；
- CSV / JSON / XLSX 导出（xlsx 已用 openpyxl 校验）；
- Web API、代理配置持久化、补全结果删除接口（选中删除/无效索引校验）、页面服务。



---

## 合规声明

- 本工具的 ICP 备案数据来自**工信部官方备案系统**（`beian.miit.gov.cn` / `hlwicpfwc.miit.gov.cn`），但调用的是该网站网页前端使用的内部查询接口（带 Token/Sign 校验与滑块验证），**并非工信部对外公开发布、有文档和兼容承诺的开放 API**，因此接口路径、参数或校验方式可能随对方前端更新而失效。
- 企业名称补全使用 RiskBird 的非官方检索接口，需要你自行提供合法的浏览器 Cookie，并遵守其服务条款。
- 请仅用于你有权进行的资产梳理/研究用途，控制请求频率（请勿随意调大限速或调小窗口），遵守目标站点条款与当地法律法规。

## 致谢

本工具的部分功能参考了 Fine 项目和 [xz.aliyun.com/news/19064](https://xz.aliyun.com/news/19064) 文章的实现思路，特此致谢。

## 许可协议

本项目基于 [MIT License](LICENSE) 开源。

