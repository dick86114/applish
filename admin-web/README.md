# admin-web · applish 管理后台

React + TypeScript + Vite 单页管理后台，按设计方向 A（原生桌面 Native Craft）实现：全宽桌面工作区（侧栏导航 + 主列 + 可拖拽宽度的详情栏；769–1180px 详情栏为右侧覆盖抽屉；≤768px 为移动端壳：顶栏 + 底部 3 Tab + 全屏版本详情 + Bottom Sheet）、登录、上传新安装包、产品信息、回滚确认、外观切换与 toast；支持后台新增产品、一次性发布令牌管理、存储与清理视图以及数据统计看板。桌面侧栏底部与移动设置 Bottom Sheet 显示当前运行容器版本（如 `v0.2.4`），来源为服务端只读会话响应 `GET /api/v1/admin/session` 的 `version` 字段（不是前端写死的版本号）。

构建产物输出到 `admin-web/dist`，`base: '/admin/'`，静态资源引用 `/admin/assets/...`。运行时零外链：无外部字体、CDN、图标库或统计脚本；界面图标为内联 SVG，品牌标识与 favicon / apple-touch-icon / PWA 图标为 `public/` 下的本地 PNG/ICO 资源，样式为手写 CSS（含 CSS 变量与 `prefers-color-scheme` / `data-theme` 明暗主题）。

## 命令

要求 Node.js ^22.22.2 / ^24.15.0 或 ≥ 26（推荐 24 LTS；CI 与 Docker 镜像使用 Node 24），npm ≥ 10。

```bash
cd admin-web
npm ci            # 安装锁定依赖（package-lock.json 必须提交）
npm run dev       # 本地开发：http://localhost:5173/admin/，/api 代理到 127.0.0.1:8081
npm test -- --run # Vitest + jsdom + React Testing Library
npm run build     # tsc --noEmit + vite build → dist/
npm run preview   # 预览构建产物：http://localhost:4173/admin/（/api 同样代理到 127.0.0.1:8081）
npm run check:dist # 校验 dist 的 /admin/ 本地资源与 manifest 完整且无外部运行时资源
```

本地联调后端：

```bash
cd server
export DIST_ADMIN_TOKEN_SHA256="$(printf '%s' 'dev-admin-token' | shasum -a 256 | awk '{print $1}')"
# ... 其余 DIST_* 配置见仓库根 README / deploy 文档
go run ./cmd/dist-publisher
# 另开终端：cd admin-web && npm run dev
```

`vite.config.ts` 已配置 dev/preview 代理：`/api` → `http://127.0.0.1:8081`（同源 cookie 会话可用）。

## 品牌资源

- **来源**：主人提供的 `appupdate` 图标资源包（QM icon 导出，`appupdate-icons.zip` 的 `web/` 目录）；PNG/ICO 原样复制，不重编码、不压缩，字节与资源包一致。
- **路径映射**：资源放在 `admin-web/public/`；Vite `base: '/admin/'` 会把 `public/` 下的文件原样复制到 `dist/` 根，运行时 URL 为 `/admin/<文件名>`。`index.html` 的 `<link>` 与 `manifest.json` 的 `icons[].src` 统一使用 `/admin/` 前缀；Go `serveAdmin` 对根级文件返回 `no-cache` 并按扩展名设置 Content-Type（png / ico / json）。
- **文件清单与用途**：

| 文件（`admin-web/public/`） | 运行时路径 | 用途 |
| --- | --- | --- |
| `favicon.ico` | `/admin/favicon.ico` | 多尺寸（16×16 + 32×32）浏览器 favicon |
| `favicon-16x16.png` | `/admin/favicon-16x16.png` | 16×16 PNG favicon |
| `favicon-32x32.png` | `/admin/favicon-32x32.png` | 32×32 PNG favicon |
| `favicon-96x96.png` | `/admin/favicon-96x96.png` | 96×96 备用图标 |
| `apple-touch-icon.png` | `/admin/apple-touch-icon.png` | 180×180 iOS 主屏图标 |
| `icon-192x192.png` | `/admin/icon-192x192.png` | PWA 图标；登录页与空态的 `BrandMark`（`src/components/Icons.tsx`） |
| `icon-512x512.png` | `/admin/icon-512x512.png` | PWA 图标 |
| `icon-maskable-512x512.png` | `/admin/icon-maskable-512x512.png` | PWA maskable 图标 |
| `manifest.json` | `/admin/manifest.json` | PWA 清单（`name`「applish 管理后台」、`short_name`「applish」、`start_url`/`scope` `/admin/`、主题/背景色 `#ffffff`、`display: standalone`） |

- **如何替换**：把新资源按同名文件放入 `admin-web/public/`（保持原文件字节）；若文件名或尺寸变化，同步更新 `admin-web/index.html`、`admin-web/public/manifest.json` 与 `src/components/Icons.tsx` 中 `BrandMark` 的 `src`。替换后运行 `npm run build && npm run check:dist`（校验 `index.html` 的 `/admin/...` 本地引用、manifest 的 `start_url`/`scope` 及 `icons[].src` 均存在且无外链）。
- **未纳入的资源**：不使用 `web/og-image.png`（含 QM 水印，且管理后台为 `noindex` 私有页面，无需社交分享图）；不纳入 `android/`、`ios/`、`macos/`、`windows/` 原生图标与 `extra/icon.svg`（263KB 内嵌位图，且本平台只有 Server + Web，无原生客户端）。

## 页面与交互

- **登录页**：品牌标识与标题、管理口令输入（可显示/隐藏）；401「口令不正确」、429「尝试次数过多」、503「未配置管理口令」、网络错误均有中文提示；外观切换可用；页脚仅保留「仅限管理员」。
- **主窗口**
  - **桌面壳与响应式**：应用铺满视口（`100vh` + `100dvh` 回退，无 1400px 居中上限 / 圆角外框 / 壁纸留白）。断点为 **≥1181px 三栏 / 769–1180px 两栏 + 覆盖抽屉 / ≤768px 移动端壳**（旧 ≤760px 顶部堆叠侧栏与列表后堆叠详情已废弃；768 与 769 为新移动/桌面分界）。≥1181px 三栏：侧栏 232px（1181–1280 为 208px）、主列 `minmax(0, 1fr)`、详情栏默认 `clamp(400px, 30vw, 460px)`（1181–1280 为 400px、1440 约 432px、1920 为 460px）；主列与详情栏之间渲染可拖拽分隔条（8px，`role="separator"`、`aria-orientation="vertical"`、`aria-label="调整详情栏宽度"`、`aria-valuenow/min/max`、`aria-controls`；Pointer Events + `setPointerCapture` 1:1 拖动，`(pointer: coarse)` 下透明命中区扩到 44px；范围 360–720px、≤55% 视口、且主列始终 ≥480px；双击复位默认并清除存储；键盘 ←/→ 步进 16px（← 加宽 / → 变窄）、Home/End 到边界、Esc 或 `pointercancel` 取消拖动并回退不持久化；宽度持久化到 `localStorage['applist.inspectorWidth']`，仅 UI 偏好，非法/越界/无存储回退默认，仅版本页三栏写入/生效，统计页与存储页不写入）。跨断点焦点迁移：分隔条持焦时视口缩小（≥1181 → ≤1180/768）焦点迁移到选中版本行/抽屉关闭按钮/主区标题，不会落到 `<body>`。**769–1180px** 两栏（侧栏 196px + 主列）且**不显示分隔条**：选中版本行或行内 ⋯ 菜单「编辑更新日志」后，详情栏以右侧覆盖抽屉滑入（`position: fixed`，宽 `min(440px, 92vw)`，`role="dialog"` `aria-modal="true"`；关闭时 `aria-hidden` + 隐藏并保留表单状态；全屏遮罩点击关闭；关闭按钮 `aria-label="关闭版本详情"`；Esc 关闭，嵌套确认弹窗打开时让出 Esc/Tab 并临时移除 `aria-modal`；初始焦点进入抽屉、行内「编辑」聚焦更新日志、Tab 焦点圈定、关闭后焦点归还触发行；复用同一 `Inspector` 与逻辑）。**≤768px 移动端壳**见下文；统计页主区 `max-width: 1320px` 居中、存储页与版本页共用全宽壳。
  - 标题栏（56px）：产品切换菜单（产品单选列表 + 「新增产品…」，是全局唯一的新增产品入口）+ 产品名旁独立铅笔按钮（`aria-label="编辑产品信息"` / `title`，与 `.product-btn` 同级不嵌套，桌面 34px、触控与 ≤768px 44px）；右侧连接状态收成绿点（`.tb-status`，`title` 与 `.visually-hidden` 完整文案「已连接 · host，会话至 … / 管理 API 同源连接」）；打开公开页为图标链接（`aria-label="打开公开页"`，`target="_blank" rel="noopener noreferrer"`）；不再重复显示当前视图名称。
  - 侧栏：工作区导航 3 项（版本〔带版本计数〕、数据统计、存储与清理，`aria-current`）；链接组（公开地址 `/p/<product>/`、官网与源码、发布页；后两者仅在合法 http(s) 地址时显示，图标 + `title` tooltip，`target="_blank" rel="noopener noreferrer"`，无空态提示）；底部外观三段（保留 `aria-label="界面外观"`，跟随系统/浅色/深色）与退出登录；退出登录下方以小号次要文字（等宽 11px、`--muted`）显示当前运行版本（`.side-version`，如 `v0.2.4` / `dev`；`title="版本 …"` + `.visually-hidden`「版本 」前缀供读屏，无额外说明句；服务端未提供或值非法时整行隐藏）；不再显示与顶栏重复的产品卡与空链接提示。
  - 中间：标题「版本」+ 右侧主按钮「上传安装包」（`aria-label="上传新安装包"`，移动端收成 44px 图标按钮）；**平台 Tab** 由 `platformsPresent(releases)` 动态生成（macOS / Android / 其他平台，按 mac → android → 其他排序，图标 + `platformLabel()` + 版本计数徽标，未知平台回退 `IconLayers` 并原样显示标签），`role="tablist"`/`role="tab"`（`aria-selected`、`aria-controls`、roving tabindex、←/→/Home/End 键盘切换）+ `role="tabpanel"`；不再有平台筛选分段、平台分组头或页脚计数。切换平台时当前选中版本属于该平台则保留，否则选该平台默认版本（优先 stable latest，无 macOS 时默认第一个平台）；右侧详情/全屏详情始终显示当前可见平台内的版本。**通道筛选**按当前平台 `channelsPresent()` 计算，仅 1 种通道时整组隐藏；≥2 显示紧凑分段「全部（`aria-label="全部通道"`）/ stable / beta / preview」（移动端横向 chips）。**搜索**默认收起为图标按钮（`aria-label="搜索版本"`、`aria-expanded`），点击展开输入并聚焦，`Esc` 收起并清空；移动端顶栏同一按钮为 toggle（展开时 `aria-label="关闭搜索"`，再次点击收起并清空），离开版本页时重置搜索状态与查询词；切换平台（点击 Tab、方向键或刷新导致平台变化）时通道筛选回到「全部」，过滤当前平台的 `version / channel / assets.filename / displayName`。**版本行**：`v6.5.8` + 状态徽标（`latest` ✓ 绿、非 stable 通道 `beta`/`preview` 琥珀、`强制更新` ⚠ 琥珀，stable 行内省略；颜色 + 图标/文本，不只靠颜色）+ 副行 `assetSummary`（文件名 · 架构 · 大小，移动端省略文件名前缀）+ 日期短格式 `MM-DD`（`title` 完整时间）；行内只保留**下载图标按钮**（单安装包为 `<a href download referrerPolicy="no-referrer">` 公开直链，`aria-label="下载安装包 v…（…）"`；多安装包为展开按钮 `aria-label="下载安装包 (n) v…（…）"`，`aria-expanded`/`aria-controls` + 行内 `v-download-panel` 文件列表，默认收起；`asset.url` 缺失回退 `/files/<product>/<platform>/<channel>/<version>/<filename>`（`channel` 缺省 `stable`），非法协议不渲染）与**⋯ 更多菜单**（`aria-label="更多操作 v…（…）"`，`aria-haspopup="menu"`/`aria-expanded`，`role="menu"`/`menuitem`，portal 到 `document.body` 固定定位并按空间上下翻转避免被 `.list-scroll` 裁剪；菜单项依次为「编辑更新日志」〔`aria-label="编辑 v…（…）"`，选中并聚焦更新日志〕、「设为当前版本」〔仅非 latest，`aria-label="设为当前 v…（…）"`〕、「发布说明」〔合法 `releasePageURL`，外链 `target="_blank" rel="noopener noreferrer"`〕、「查看下载页」〔仅 stable 当前版，外链〕；方向键/Home/End/Esc/点击外部关闭并把焦点归还 ⋯ 按钮）。筛选/搜索无匹配显示行内空态「没有符合条件的版本」+「清除筛选」；无任何版本保留全局上传空态；loading / error 状态保留。
  - 右侧详情栏（三栏右侧 / 769–1180px 覆盖抽屉 / ≤768px 全屏版本详情页均复用同一 `Inspector`）：头部徽标行 + 版本号 + 平台图标与名称 + 日期（可聚焦，`title`/`aria-label` 含完整路径与时间；Android 另显示 `versionCode` 小字）；更新日志（label 旁 `ⓘ` 说明保存后的公开页规则，按当前通道动态生成：stable 保存后会重新生成公开页，其他通道不改动公开页且不公开展示；无字符计数与常驻帮助句）；发布设置（原生 `<input type="checkbox">` 强制更新 + 自定义开关 UI，标签可访问名与 title 保留；`<details>`「版本约束与链接」默认折叠，摘要胶囊显示「最低 x」「已设发布页」，字段校验失败时自动展开；最低支持版本 placeholder「6.4.0（可留空）」且沿用严格低于当前版本校验）；安装包（多安装包时 `.seg` 按钮组 `aria-label="选择安装包"` + `aria-pressed`）、安装包显示名、文件名（行右「大小 · 架构」提示 + `ⓘ` 旧 URL 兼容说明「修改文件名/显示名不会影响已发出的旧下载链接。」，无常驻 note-box）、SHA-256 只读代码块 + 复制图标按钮（`aria-label="复制 SHA-256"`）；底部操作一行「保存更改」（flex:1，dirty 时可用）+「回滚」/「设为当前…」（`aria-label` 与可见短文案一致，`title` 全称；确认弹窗保留风险说明）；保存状态 `role="status"` 常驻（仅保存中 / 有未保存的更改时显示文本与琥珀点，clean 为空，不显示「所有更改已保存」），字段级校验与错误提示保留。`ⓘ` 说明与日期完整信息当前由 `aria-label` + 原生 `title` 提供，键盘 focus / 触屏下原生 `title` 不可见。
  - **≤768px 移动端壳**：隐藏侧栏与桌面标题栏，改为 **52px 顶栏**（`env(safe-area-inset-top)`；左：产品切换按钮〔图标 + 名称 + ▾，打开「产品与设置」Bottom Sheet〕+ 铅笔按钮〔44px，`aria-label="编辑产品信息"`，打开全屏 `ProductModal`〕；右：版本页搜索图标〔`aria-label="搜索版本"`〕/ 统计页刷新图标〔`aria-label="刷新数据"`〕+ `⋯`〔`aria-label="更多"`，打开产品与设置 Sheet〕）+ 内容 + **56px 底部 3 Tab**（`env(safe-area-inset-bottom)`；版本 `IconLayers` / 统计 `IconAnalytics` / 存储 `IconDatabase`，`aria-current="page"`，3 个等价可访问按钮）。**产品与设置 Bottom Sheet**（`role="dialog"` `aria-modal`、遮罩/Esc 关闭、焦点圈定、关闭归还触发按钮）：产品列表（当前 `aria-pressed` 勾选）+「新增产品…」、外观三段（沿用 `ThemeSwitch` / `data-theme` / `theme-init.js`，无内联脚本）、打开公开页 + 仅合法 http(s) 的官网与源码/发布页链接、绿点会话状态 + 到期时间、危险色退出登录、底部小号次要文字运行版本（`.m-sheet-version`，与桌面同一 `session.version` 来源；顶栏不新增拥挤元素；缺失/非法时隐藏）。**版本页（移动）**：标题「版本」+ 44px 上传图标按钮（`aria-label="上传新安装包"`）；平台 Tab 横向滚动胶囊（`overflow-x:auto`、隐藏滚动条、左右边缘渐隐）；通道 chips 仅多通道显示；版本行卡片（整行可点 → 全屏详情，右侧 44px 下载图标 + ⋯；不放置设当前/发布说明/查看下载页）。**行操作 Bottom Sheet**（点行尾 ⋯；`role="dialog"` `aria-modal`，遮罩/Esc 关闭、焦点圈定、归还焦点）：标题（版本 + 平台 + 日期）、动作组（下载安装包含资产数/大小、编辑更新日志、设为当前版本〔非 latest〕、复制 SHA-256〔单资产一项；多资产按架构/文件名逐项列出，复制对应资产哈希〕）、链接组（发布说明、查看下载页）、取消。**全屏版本详情页**：点行进入，覆盖并卸载底栏/顶栏，页高 `100vh` 回退 `100dvh`，`role="dialog"` `aria-modal`；顶栏返回按钮 44px（`aria-label="返回版本列表"`）+ 版本号 + 徽标；表单复用同一 `Inspector`（更新日志、强制更新开关、折叠「版本约束与链接」、安装包 tab / 显示名 / 文件名 / SHA-256 复制）；底部固定操作栏「回滚」图标按钮（`aria-label="回滚"`，非 latest 为「设为当前…」）+「保存更改」主按钮 + 保存状态；内容区 `flex:1; min-height:0; overflow-y:auto`，`scroll-margin-bottom` 预留底栏，输入控件 ≥44px/16px 避免 iOS 缩放；保存 / 回滚 / 设为当前 / 校验 / 嵌套确认 Modal 行为与桌面一致。**统计页 / 存储页（移动）**：在当前移动壳内单列可用（表格独立横向滚动、无横向页面溢出；存储确认 Modal 全屏化）；统计页已在 PR-3 重排为 4 核心 KPI（2×2）/ SVG 趋势图 / 版本分布 / 分发请求 / 默认折叠的更多分析 / 口径 Popover，且 `(pointer: coarse)` 下统计范围/趋势分段、卡片内分段、统计图标按钮与更多分析摘要均为 ≥44px。**Modal / ProductModal 移动全屏**：≤768px 所有 `.overlay .sheet` / `.overlay .dialog` 变为全屏（`padding:0; width:100%; height:100dvh; border-radius:0; margin:0`，头部关闭 44px、底部固定操作栏 + 安全区），标题「编辑产品信息」、保存「保存」、关闭/令牌/轮换/二次确认与 aria-label 不变。
- **上传新安装包弹窗**：副标题精简为「为 {productName} 创建版本并发布。」；平台（macOS/Android）、通道（stable/beta/preview）、版本号、versionCode（Android 必填，help 仅「正整数」）、架构、拖拽/选择安装包（前端校验扩展名/文件名/大小，已选文件显示「待上传」与更换提示）、更新说明、发布页地址、安装包显示名、强制更新、允许覆盖已有版本；XHR 上传进度条、错误提示（含 409 冲突）、发布按钮；发布成功后刷新列表并选中新版本；页脚提示「stable 立即更新公开页」/「{channel} 不更新公开页」。
- **新增产品弹窗**（产品切换菜单中的「新增产品…」；无产品时也可在空态「新增产品」按钮直接新增）：副标题为「创建产品并生成一次性发布令牌。」；产品 ID（help「仅小写字母、数字、_、-，需以字母或数字开头，1–32 位；创建后不可修改。」）、产品名称、副标题、官网地址、发布页地址；ID 正则 `^[a-z0-9][a-z0-9_-]{0,31}$` 与后端资料校验规则一致；成功后展示一次性发布令牌（TokenReveal 仅一处「关闭后无法再次查看，请立即保存。」警告、复制按钮）与「已切换到新产品。」提示，刷新产品列表并切到新产品；明文令牌仅保存在弹窗组件内存中，关闭即丢弃，不写入存储/URL/日志。
- **产品图标安全校验**：`ProductIcon` 仅在服务端 `iconURL` 严格匹配同源 `/p/<product>/assets/icon-<12 位小写 hex>.(png|jpg)` 且当前产品段匹配（`isValidProductIconURL` 要求传入合法 product，缺失/空/非法产品默认返回 false）时渲染 `<img>`；外部主机、协议相对 `//`、`javascript:`、查询/片段、其他扩展名或跨产品路径一律不渲染图片、不发请求，回退现有字母占位（布局与文案不变）。
- **编辑产品信息弹窗**（由顶栏/移动顶栏产品名旁铅笔按钮 `aria-label="编辑产品信息"` 进入；侧栏不再有「编辑产品信息」入口；≤768px 全屏呈现同一 Modal，标题/按钮/aria-label 不变）：无副标题；图标选择与预览（PNG/JPEG ≤ 512 KiB，可移除；help 精简为「PNG / JPEG，≤ 512 KiB，建议 512 × 512。」）、产品名称、副标题、只读产品 ID（help「创建后不可修改。」）、官网地址、发布页地址；「发布令牌与来源」显示 `registry` / `env` badge（title 释义：registry「通过后台新增的产品」/ env「由 .env 的 DIST_TOKENS 管理」）：registry 产品提供「重新生成发布令牌」二次确认（标题 + 确认问题 + 一句「旧令牌立即失效…」警告）与一次性新令牌展示，env 产品提示「由 .env 的 DIST_TOKENS 管理，无法在后台轮换。」并禁用轮换；保存按钮文案为「保存」。保存后先 `PUT profile` 再上传/移除图标并刷新界面。
- **存储与清理视图**（侧栏工作区导航）：占用概览（安装包总计、安装包文件（files/）、磁盘剩余/总量/使用率与按平台占用）、版本存储列表（版本、大小、发布时间、versionCode、各通道 `latest` / `当前 latest` 标记、文件明细、是否可删除）、保留策略设置（自动清理开关、保留最近 N 个版本 1–100、同时保留最近 D 天内发布的版本 0–3650（0=不启用），说明「最近 N 个 ∪ 最近 D 天内发布 ∪ 任意通道 latest」并集规则；保存后 toast）、删除版本确认弹窗（行级删除：latest 禁用并说明原因，说明会删除所有通道的清单与安装包并重建 history/公开页；同版本存在于多个通道时，每个通道徽标旁提供单通道删除按钮，只删该通道清单与安装包、不影响其他通道，仅在该通道 latest 指向时禁用）、清理旧版本预览→确认（候选原因/skipped/预计释放空间；后端 reason code 精确映射中文）、清理未引用文件预览→确认（候选显示通道）；loading / empty / error 状态齐全。
- **数据统计看板**（侧栏工作区导航；按 `GET /products/{product}/analytics?days=N` 契约渲染，无第三方图表库，图表全部为自绘内联 SVG（趋势图 / 采用曲线 / 迷你折线）与 CSS；PR-3 改版为「核心指标优先 + 渐进式披露」）：
  - **顶部**：`<h1>数据统计</h1>`（无副标题）；统计范围切换 7 / 30 / 90 / 180 天（切换重新请求并带 `days` 参数，默认 30 天，`aria-pressed`）、刷新图标按钮（`aria-label="刷新"`）、`ⓘ` 口径与隐私按钮（`aria-expanded` + `aria-controls`，Popover 默认收起，点击外部 / Esc / 关闭按钮关闭并把焦点归还按钮）、紧凑更新时间（`MM-DD HH:mm`，完整 `generatedAt` 与本地刷新时间在 `title`、`.visually-hidden` 与 Popover 内）。原顶部大说明框移除，口径与隐私收进 Popover：样本提示「活跃/版本/留存为已开启匿名统计的样本 · 下载/检查为服务端请求计数」、后端 `sampleNote`、隐私说明（仅聚合数据，不含账号、密钥、用量与个人数据，默认关闭）、服务端请求计数口径（10 分钟指纹去重、不代表独立设备数、下载请求数不代表安装成功、`DIST_SERVE_STATIC=false` 时为 0、不可与样本指标相除）、留存口径、采用时延口径、保留策略（日汇总 400 天 / 设备记录 365 天）与更新时间。
  - **核心 KPI（首屏 4 卡，全部来自现有 API 字段）**：① 今日活跃 `totals.activeInstalls['1d']` + 较昨日变化（由 `daily` 最后两日 `active` 推导，前一日为 0 时不显示百分比）+ 近 7 日迷你折线（装饰 `aria-hidden`）；② 近 7 天活跃 `totals.activeInstalls['7d']` + 副行「近 30 天 `totals.activeInstalls['30d']` · 按设备去重」；③ 最新版采用率 `summarizeAdoption(versionDistribution, latestVersions).rate` + 待更新设备数与占比（`outdatedInstalls` / `pendingShare`）+ 两段进度条（无已知 latest 时显示 `—` 与「暂无已知最新版本」/「暂无版本分布样本」，不显示误导性 0%）；④ 更新次数 `totals.updates` + 每活跃设备 `updatesPerActive`。英文缩写（DAU/WAU）仅在 `title` 辅助说明，主标签与徽标为中文。
  - **主趋势卡（约 60% 宽）+ 版本分布 / 平台占比卡并排**：活跃趋势为自绘内联 SVG（`role="img"` + `aria-label` 汇总峰值/最后一日/日期范围 + 指针悬停 tooltip）：活跃按平台分色折线（`daily[].byPlatform`，macOS/Android/其他走 `--chart-1/2/3`），更新 / 下载 / 检查为单线面积图（`daily[].updates / downloads / checks`），可切换指标（`aria-pressed`），保留 `<details>`「数据表」逐日表格（`每日活跃趋势逐日数据` 等 caption）。版本分布按 `installs` 降序展示前 4 项（平台图标 + 版本 + `最新版本`/`待更新` 标记 + 比例条 + 安装数·平台内占比；卡头小字注明「占比为平台内活跃样本占比」，即 API `versionDistribution[].share` = 该版本活跃样本设备数 ÷ 该平台活跃样本设备数），超过 4 项时提供「全部 N / 收起」按钮（`aria-expanded`，其余行通过 `hidden` 保留在 DOM）；平台占比为 `platforms[]` 堆叠条 + 图例（设备数 · `share`）。仅信任后端 `isLatest` / `outdated` 字段，preview/超前版本与无 stable latest 平台不带标记。
  - **次屏两卡**：新装留存 D1 / D7 / D30（值取 `retention.d1Rate/d7Rate/d30Rate`，到期设备数取 `aggregateRetention(cohorts, key)`；范围不足以覆盖 N 天或 `eligible === 0` 时显示 `—` 并注明「窗口不足 N 天」/「暂无满期队列」，副行 `retained / eligible 台`）；更新与采用 4 小卡：更新设备数 `updateFunnel.updatedDevices`、首装最新版 `updateFunnel.firstLaunchNewVersion`、50% 采用时延 `releaseAdoption.p50Hours`、90% 采用时延 `releaseAdoption.p90Hours`（`null` 显示 `—`；`p75` 在 tooltip 中给出）。
  - **分发请求（独立卡）**：明确标注「服务端请求计数」与「≠ 独立设备数 · 不等于安装成功 · 不与样本指标相除」；检查请求 `updateFunnel.checks`、下载请求 `updateFunnel.downloads`（`DIST_SERVE_STATIC=false` 时为 0，tooltip 说明）；右侧「下载最多」Top 3 来自 `downloads[]` 按 `count` 降序（文件名 + 迷你条 + 次数）。不与任何样本设备指标相除。
  - **更多分析（默认折叠，按钮 `aria-expanded` + `aria-controls`，内容始终挂载在 DOM，展开后为 8 个 `<details class="an-acc">` 手风琴）**：① 新装队列留存（cohort 热力表，`eligible=0` 显示 `—`；后端提供 `d14`/`d14Rate` 时显示 D14 列，缺省自动隐藏；摘要 meta 同步隐藏 D14）；② 版本采用曲线（下拉选择版本，SVG 柱线图展示发布后每日 `installs/share`，标 D0/D1/D7 检查点与「24 小时占比 / 7 天占比 / 当前占比」，可展开「数据表」；D 偏移按 `publishedAt`（UTC+8 日界）与 `dailyInstalls[].date` 的日差计算，超过 400 天保留窗口被 clamp 的旧版本会从如 D50 起显示，窗口外的 D0/D1/D7 显示 `—` 且不放标记）；③ 旧版本滞留（`stale` 表；`releasedAt` 为空时发布时间与已发布天数均显示 `—`）；④ 版本迁移 Top（`updateEvents` 前 10 项、次数与占比）；⑤ 更新节奏（更新总次数、每活跃设备更新次数 + 每日更新次数表）；⑥ 下载与检查排行（安装包下载排行含 `web`/`app`/`lastDownloadedAt`，检查请求排行 UA 无法解析显示「未知版本」）；⑦ 用户画像（架构 / 系统版本 / 语言分布表，仅匿名聚合；平台分布见上方「平台占比」）；⑧ 设备结构（已知 / 新增 / 回访 / 沉默设备（30 天，固定口径不随窗口变化）/ 活跃粘性 `stickinessDauMau`）。
  - **空态 / 加载 / 错误**：`telemetry.installsKnown === 0` 或 `lastHeartbeatAt === null` 且样本全 0 时展示紧凑提示「暂无匿名统计心跳样本」与「用户开启「匿名使用统计」后开始显示活跃/版本/更新数据；下载与检查统计已实时可用。」，样本 KPI 展示 0 / `—`，趋势「活跃 / 更新」显示短空态并可切「下载 / 检查」，分发请求与下载/检查排行（`DIST_SERVE_STATIC=true` 时的真实计数）仍正常展示；加载态为 spinner + 4 个 KPI 骨架与图表骨架；错误态 `role="alert"` 含中文文案与重试按钮（不泄露敏感信息）；数据统计可达错误码映射：`invalid_days`（400）、`invalid_product`（400）、`unauthorized`（401）、`product_not_found`（404）、`not_found`（404）、`method_not_allowed`（405）、`admin_not_configured`（503）、`internal_error`（500）。
  - **可访问性**：每个区块为带名称的 `region`（核心指标 / 活跃趋势 / 版本分布 / 新装留存 / 更新与采用 / 分发请求 / 更多分析）；图表带 `role="img"` 与可读 `aria-label` 汇总并提供 `<details>` 数据表；所有表格带 `caption` / `scope`；范围与趋势切换按钮使用 `aria-pressed`；状态不只靠颜色（图标 + 可见/隐藏文本 + `title`）；≤768px 2×2 KPI、卡片/单元格 `min-width: 0`、表格独立横向滚动、文件名与次要文案省略号截断，无页面级横向溢出；明暗主题、响应式与 `prefers-reduced-motion` 沿用现有样式体系。
  - **已知口径/契约假设**：`retention.cohorts` 含 `d1/d7/d14/d30` 与汇总 `d14Rate`（后端恒返回；缺失时 D14 列/卡自动隐藏）；`shares/rates/stickiness` 按 0–1 比例渲染为百分比；采用曲线 D0/D1/D7 由 `publishedAt`（UTC+8 日界）与 `dailyInstalls[].date` 计算日差得出（不假设首项为发布日，兼容 400 天保留窗口 clamp 的旧版本）；`outdated` 由后端按「严格低于该平台 stable latest」判定，前端只信该字段；不编造 API 不存在的指标（漏斗转化率、地区、收入、崩溃、按平台留存、实时在线、安装成功数、版本分布时序、同比基线）。
- **回滚 / 设为当前确认弹窗**：展示目标版本与影响说明；失败时保留弹窗并显示错误。
- **可访问性**：所有控件有关联 label、可见焦点、键盘可操作（平台 Tab roving tabindex + 方向键/Home/End、菜单/菜单项方向键与 Esc 焦点归还、弹窗/抽屉/Bottom Sheet 焦点陷阱与 Esc 关闭、多安装包下载列表按钮 Enter/Space 展开/收起）、`role="alert"` 错误提示、`role="dialog"` + `aria-modal`（覆盖抽屉 / 全屏详情 / 弹层，嵌套确认弹窗打开时让出 Esc/Tab 并移除 `aria-modal`）、状态不只靠颜色（图标 + 文本/tooltip）、`prefers-reduced-motion` / `prefers-reduced-transparency` / `prefers-contrast` 支持；≥44px 触控目标（`(pointer: coarse)` 与 ≤768px：图标/行操作 44px、底部 Tab 56px、Bottom Sheet 动作 48px、输入控件 ≥44px/16px，coarse 下频道胶囊/外观分段/上传平台分段/统计刷新与口径图标/统计范围与趋势分段/卡片内分段/更多分析摘要（`.an-acc > summary`）/更多分析展开按钮（`.an-link-btn`）/登录密码框同样 44px）；正文 14px。`index.html` viewport 为 `width=device-width, initial-scale=1, viewport-fit=cover`。

> 口径说明：后台版本列表「下载安装包」直接访问公开 `/files/...` 直链（同源或 http(s)，`referrerPolicy="no-referrer"`，不读取/拼接管理令牌）；点击下载会经 `/files/` 计入服务端 web 来源下载计数（管理员在后台点击同样计入）。

## API 对接（同源 `fetch` + `credentials: 'same-origin'`）

管理端只调用 `/api/v1/admin/*`，按实施计划 §2.2–2.5 契约实现，见 `src/api/client.ts`：

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| POST | `/login` | `{token}` → 200 `{ok:true}` + HttpOnly cookie；401/429/503 |
| POST | `/logout` | 204 |
| GET | `/session` | 200 `{authenticated:true,expiresAt,csrfToken?,version?}` 或 401（`version` 为运行中服务端构建版本，缺失/未配置时省略，见「运行版本显示」） |
| GET | `/products` | `{products:[{product,profile,releaseCount,source?,createdAt?,updatedAt?,canRotateToken?}]}`（`source`: `env`/`registry`；缺失时按 `env` 兼容） |
| POST | `/products` | JSON `{product,name?,tagline?,websiteURL?,releasesURL?}` → 201 `{product,token,profile}`（`token` 明文仅一次） |
| POST | `/products/{product}/token/rotate` | 轮换 registry 产品令牌 → 200 `{product,token}`；env 产品 409 `env_managed_product` |
| GET | `/products/{product}/releases` | `{product,profile,releases:[Release]}`（含 `isLatest`） |
| PUT | `/products/{product}/profile` | JSON `{name,tagline,websiteURL,releasesURL}` → `{profile,landingURL}` |
| POST | `/products/{product}/icon` | multipart `file`（PNG/JPEG ≤ 512 KiB）→ profile（兼容直接 profile 或 `{profile,...}`） |
| DELETE | `/products/{product}/icon` | 可选；移除图标 |
| PATCH | `/products/{product}/releases/{platform}/{channel}/{version}` | JSON 可选字段：`notes`/`mandatory`/`minSupportedVersion`/`releasePageURL`/`assets[]` → `{release,landingURL}`；通道路径重命名仅影响当前通道，旧共享布局保留兼容 follow-up |
| DELETE | `/products/{product}/releases/{platform}/{version}` | 删除版本（所有通道 manifest + 对应通道路径安装包并重建历史/落地页；不触碰旧共享目录）；任意通道 latest 409 `version_is_latest` |
| DELETE | `/products/{product}/releases/{platform}/{channel}/{version}` | 按通道删除版本（仅该通道 manifest 与通道路径安装包；其他通道与旧共享目录不受影响）；仅该通道 latest 409 `version_is_latest` |
| POST | `/products/{product}/rollback` | JSON `{platform,channel,version}` → rollback 响应（兼容 `{release,landingURL}` 或直接 manifest） |
| POST | `/products/{product}/publish` | multipart：`platform/channel/version/versionCode/arch/file/notes/mandatory/minSupportedVersion/releasePageURL/displayName/allowReplace` → 201/200 publish 响应；使用 `XMLHttpRequest` 显示上传进度 |
| GET | `/products/{product}/storage` | `{product,totalBytes,filesBytes,disk?,platforms:[{platform,totalBytes,versions:[...]}]}` |
| GET | `/products/{product}/analytics?days=N` | 数据统计 `AnalyticsResponse`（§2.1 契约：`totals`、`daily`、`platforms`、`segments`、`versionDistribution`、`adoption`、`stale`、`updateEvents`、`updateFrequency`、`releaseAdoption`、`updateFunnel`、`retention`、`downloads`、`checks`、`telemetry`）；客户端 `resolveAnalytics` 对缺省字段做零值/空数组容错 |
| GET/PUT | `/products/{product}/retention` | `{keepVersions,keepDays,autoCleanup}`（GET 返回设置，PUT 校验 1–100 / 0–3650 并返回保存结果） |
| POST | `/products/{product}/cleanup` | JSON `{dryRun}`（服务端空 body/`{}`/缺省默认 `true` 仅预览，前端预览/执行均显式发送 `true`/`false`；非对象 JSON body 返回 400 `request body must be a JSON object`，非布尔 dryRun 返回 400）→ `{dryRun,keepVersions,keepDays,candidates,skipped,deleted,freedBytes}` |
| POST | `/products/{product}/sweep` | JSON `{dryRun}`（同样默认 `true`；前端显式发送）→ `{dryRun,candidates,deleted,freedBytes}` |

- 所有服务端错误 `{error,message}` 由 `src/api/errors.ts` 映射为中文可读提示（含 `product_exists`、`env_managed_product`、`version_is_latest`、`unsafe_path`、`file_missing`、`invalid_retention`、`product_not_found`、`invalid_product`、数据统计可达码 `invalid_days`（400，新增）、`invalid_product`（400）、`unauthorized`（401）、`product_not_found`（404）、`not_found`（404）、`method_not_allowed`（405）、`admin_not_configured`（503）、`internal_error`（500）与未知错误兜底）；未知错误回退为 HTTP 状态说明。
- 任意已认证请求返回 401 时触发全局处理：清空会话状态并回到登录页，提示「登录已过期，请重新登录。」。
- 保存 / 回滚 / 发布 / 产品信息成功后都会重新拉取 `products` 与 `releases`，保持列表、标题栏产品信息与右侧详情栏/抽屉同步。
- 前端预校验与后端规则对齐：semver、versionCode（Android 必填 > 0）、文件名 `^[A-Za-z0-9._-]+$` 且不含 `..`/不以 `.` 开头、平台扩展名（mac `.dmg`/`.zip`，android `.apk`）、安装包 ≤ 512 MiB、图标 PNG/JPEG ≤ 512 KiB、notes ≤ 100,000 字节、displayName ≤ 80 字节单行、产品名称 1–64 字节单行、副标题 ≤ 160 字节单行、http(s) URL（无 userinfo/空白/控制字符）、最低支持版本严格低于当前版本（`minSupportedVersion < version`，semver 含 prerelease 比较，仅 `X.Y.Z` / `X.Y.Z-prerelease`，不接受 `+build` 元数据或 `v` 前缀；相等或更高提示 `最低支持版本必须低于当前版本。`；`compareSemver` 用数字字符串比较避免 >2^53 精度偏差，与服务端 `compareNumeric` 对齐）。

> 说明：`POST /icon` 与 `POST /rollback` 的响应结构做了兼容处理（直接 profile / `{profile}`、顶层 manifest / `{release}`），以适配后端实际返回；PATCH 后若响应缺少 `release` 也会用本地补丁结果更新并在刷新后以服务端数据为准。

## 运行版本显示

- **数据源（运行时真相）**：`GET /api/v1/admin/session` 的 `version` 字段（`SessionInfo.version?`）。服务端在 `main.go` 把构建期 `main.version` 通过 `handler.SetVersion(version)` 注入只读会话响应；Dockerfile 中 `ARG VERSION` → `-ldflags "-X main.version=${version}"` 与 OCI 标签 `org.opencontainers.image.version`、启动日志 `version=` 同源，`docker-publish.yml` 把发布版本（tag 去掉前缀 `v`，如 `0.2.4`）传入该 build-arg。前端不写死版本号，也不做 `VITE_*` 构建期注入。
- **为何不选 `/api/v1/health` 或构建期注入**：`/api/v1/health` 契约固定为 `{"status":"ok"}` 且公开无鉴权（Go 测试锁定不得泄露其他信息）；构建期 `VITE_APP_VERSION` 是静态值，浏览器缓存旧 SPA 或替换 `DIST_ADMIN_STATIC_DIR` 时可能与实际运行的容器版本不一致。会话字段由当前进程实时返回，仅登录后可见、沿用 `Cache-Control: no-store`、仅 GET、无新增请求/无 CSRF 影响，且 `version` 可选（旧服务端不返回时自动隐藏）。
- **显示位置**：
  - 桌面（≥769，含 ≥1181 三栏与 769–1180 抽屉）：侧栏底部「退出登录」下方 `.side-version`，等宽 11px、`var(--muted)`，视觉只显示 `v0.2.4`（`title="版本 v0.2.4"`，另有 `.visually-hidden`「版本 」前缀供读屏），不新增说明文字；`min-width:0; max-width:100%` + `.side-version-value` 的 `overflow-wrap:anywhere` 让契约允许的长版本（最长 64 字符）在窄侧栏内换行、不横向溢出，`title`/读屏保留完整值。
  - 移动（≤768）：「产品与设置」Bottom Sheet 底部 `.m-sheet-version`（等宽 11.5px、`var(--muted)`，同一数据源与无障碍文本；同样以 `.m-sheet-version-value` 换行约束避免 390px Sheet 横向溢出）；顶栏不新增元素。
  - 两处均由 `Workspace` 计算 `runtimeVersionLabel(session?.version)` 传入 `Sidebar` / `MobileSettingsSheet`，缺失时整行不渲染。
- **格式化与回退**（`src/lib/format.ts` 的 `runtimeVersionLabel`）：仅接受 `[A-Za-z0-9._+-]{1,64}`（字符集与 Dockerfile `VERSION` 校验及服务端 `sanitizeVersion` 一致；1..64 长度上限为服务端/前端另加约束，Dockerfile/workflow 不限制长度）；`X.Y.Z` / `X.Y.Z-pre` / `X.Y.Z-pre+build` / `X.Y.Z+build` 显示为 `vX.Y.Z…`（如 `0.2.4-rc.1+build` → `v0.2.4-rc.1+build`），已带 `v` 前缀不重复加；`dev` 原样显示为 `dev`（不显示 `vdev` 或假的 `0.2.x`）；`ci-abc1234` 等其他构建戳原样显示；空、非字符串或非法字符返回 `null` → 隐藏。登录后 `GET /session` 失败时 `session` 为 `null`，只隐藏版本标签，工作区其余功能不受影响。
- **一致性**：镜像标签 `org.opencontainers.image.version`、启动日志、`/api/v1/admin/session` 的 `version` 都由同一次构建的 `VERSION` 生成；镜像标签保留原值（如 `0.2.4`），页面按数字版本加 `v` 前缀显示（`v0.2.4`），`dev` 原样。更新镜像并重建容器后，刷新页面或重新登录即可看到新版本，无需重新构建前端资源。
- **测试**：`src/test/versionDisplay.test.tsx` 覆盖桌面 1440/1180/1024/769 侧栏显示、移动 390/768 设置 Sheet 显示、`0.2.5-test` 随响应变化（非写死）、`dev` 不显示假版本、无版本隐藏、登录后会话刷新失败仍可工作且隐藏、无「当前版本」冗余文案；`src/lib/format.test.ts` 覆盖 `runtimeVersionLabel` 格式化/非法值与 64/65 边界（含 `0.2.4-rc.1+build`）；`src/test/mobileCss.test.tsx` 静态断言 `.side-version`/`.m-sheet-version` 可见（无 `display:none`）且宽度/换行约束存在；Go `server/internal/publish/version_test.go` 覆盖 session `version` 字段/省略/非法值/无敏感信息/未认证 401 与已认证 405/403 不泄露、64 常量及与前端正则的跨文件一致性，以及 `/api/v1/health` 仍只返回 `{"status":"ok"}`。
- **已知限制**：登录页不显示版本（会话接口需认证）；已打开页面不会自动轮询服务端新版本（刷新页面或重新登录后更新）；本地 `go run` 无 `-ldflags` 构建显示 `dev`。

## 目录结构

```
admin-web/
  index.html                 入口 HTML（/admin/ favicon/manifest/theme-color 链接与主题预加载脚本）
  public/                    品牌静态资源（favicon / apple-touch-icon / PWA 图标与 manifest.json，原样映射到 /admin/）
  vite.config.ts             base '/admin/'、dev/preview 代理、Vitest 配置
  tsconfig.json              strict TypeScript
  package.json / package-lock.json
  scripts/check-dist.mjs     构建产物自包含与品牌资源检查
  src/
    main.tsx                 React 入口
    App.tsx                  会话检查、登录/主界面切换、全局 401 与 toast
    styles.css               方向 A 设计令牌与全部样式（明暗/响应式/reduced-motion）
    api/
      client.ts              fetch/XHR API client
      errors.ts              ApiError 与中文错误映射
      types.ts               API 类型
      client.test.ts
    lib/
      validation.ts          表单/文件预校验与 semver 比较
      validation.test.ts
      analytics.ts           数据统计格式化、占比推导、留存聚合、空样本判定与排序
      analytics.test.ts
      format.ts              字节/日期/平台与版本排序等格式化（含 `runtimeVersionLabel`：运行版本显示/回退）
      format.test.ts         平台/通道推导、版本排序、平台切换选中、短日期、资产摘要与运行版本格式化等测试
      download.ts            版本行下载 URL 安全校验、/files 兜底、落地页与发布说明链接 helpers
      download.test.ts       下载 URL 白名单、非法协议、兜底路径编码与落地页锚点测试
      clipboard.ts           复制（Clipboard API + 回退）
      theme.ts               外观偏好（跟随系统/浅/深，localStorage）
      layout.ts              桌面壳/详情栏布局：宽度默认与 360–720px / ≤55% 视口 / 主列 ≥480px clamp、断点判定（`three-pane` / `drawer` / `stacked`——`stacked` 现对应 ≤768px 移动端壳）、`applist.inspectorWidth` 持久化与 `useViewportWidth`
      focus.ts               共享焦点工具（可聚焦列表、初始焦点、Tab 圈定、可见性判断与焦点归还；Modal 与覆盖抽屉共用）
    components/
      LoginPage / Titlebar / Sidebar / VersionList / Inspector / ResizeHandle
      RowMenu（版本行 ⋯ portal 菜单：固定定位/上下翻转/键盘与焦点归还）
      MobileShell（MobileAppbar / MobileTabbar / MobileSettingsSheet）· MobileActionSheet（版本行操作 Bottom Sheet）
      UploadModal / ProductModal / RollbackModal / Modal / Toast
      CreateProductModal / TokenReveal / ConfirmModal / CleanupModal / StorageView
      AnalyticsView / AnalyticsCharts（自绘内联 SVG 趋势图〔平台折线 / 单线面积〕、采用曲线与 CSS 迷你折线）
      ProductIcon / ThemeSwitch / Icons
    test/
      setup.ts               Vitest 环境初始化
      fakeAdmin.ts           测试用内存管理 API 与 XHR 替身（含产品创建/令牌轮换/存储/保留策略/清理/扫尾/analytics 样例与空样本）
      App.test.tsx           登录、平台 Tab/通道筛选/搜索/⋯ 菜单、检查器（桌面 1440px 三栏）、回滚、上传、编辑产品信息、外观、退出等交互
      platformTabs.test.tsx  平台 Tab（动态/未知平台/无 macOS 默认第一平台/键盘 roving/aria/切换后 Inspector 归属）、通道条件隐藏、搜索展开/Esc/过滤与行内空态、行徽标/日期、行 ⋯ 菜单 portal/键盘/外部点击/焦点归还/定位计算
      mobileShell.test.tsx   ≤768 移动壳：顶栏/底部 Tab/设置 Sheet/全屏详情/行操作 Sheet/ProductModal 全屏/768↔769 边界、统计刷新与存储确认弹窗
      mobileCss.test.tsx     静态契约：viewport-fit=cover、无内联脚本、768/769/1180 断点、100dvh/安全区、44px 触控、Bottom Sheet/全屏 Modal、CSP CSS 约束
      layout.test.tsx        布局纯函数/断点模式、分隔条（拖动/键盘/ARIA/clamp/持久化）、宽壳、顶栏/侧栏、769–1180 覆盖抽屉、≤768 全屏详情与跨断点焦点管理（含分隔条 → 选中行）
      focus.test.tsx         共享焦点工具（listFocusable / focusInitialTarget / trapTabKey / restoreFocus 排除 body/html）与 Modal 焦点圈定、Escape、焦点归还测试
      versionDisplay.test.tsx 运行版本显示：桌面侧栏（1440/1180/1024/769）、移动设置 Sheet（390/768）、版本由会话响应驱动（非写死）、`dev`/无版本/会话失败回退
      versionDownload.test.tsx  版本行下载安装包入口：单/多安装包、行内展开与键盘 aria、/files 兜底与编码、非法 URL 丢弃、⋯ 菜单中的查看下载页（仅 stable latest）、发布说明外链
      productManagement.test.tsx  新增产品（顶部产品下拉与无产品空态）、顶栏铅笔「编辑产品信息」入口（侧栏不再有入口）、一次性令牌展示/复制/丢弃、令牌轮换与 env 禁用
      storage.test.tsx       存储列表、删除确认、保留策略、清理预览/确认、未引用文件清理、平台分组头样式契约与错误态
      productIcon.test.tsx   产品图标同源 URL 白名单与安全回退（非法主机/协议/路径/跨产品不渲染图片）
      analytics.test.tsx     数据统计看板：4 核心 KPI 与较昨日/采用率推导、口径 Popover（默认收起/点击外部/Esc/焦点归还）、内联 SVG 趋势图与指标切换/数据表、版本分布前 4 + 展开与平台占比、D1/D7/D30 窗口不足 `—`、更新与采用 p50/p90（null `—`）、分发请求标注与下载 Top3、更多分析默认折叠（内容仍挂载）与 8 类展开（含 D14 缺省隐藏、采用曲线旧版本 D 偏移、更新节奏/迁移/排行/画像/设备结构）、范围切换（days=7/30/90/180）、刷新、产品切换、空样本提示、无 latest `—`、移动端（≤768）渲染与 CSS 溢出/CSP 静态契约、fake 契约校验（invalid_days/405/invalid_product/401/404）、加载/错误/重试
```

## 测试与 CI

- 依赖已升级到无已知审计漏洞的版本：`vitest` 5.1.2（`@vitest/mocker` 5.1.2，移除 `tinypool`）与 `jsdom` 31.3.0（`parse5` 8.1.1），`vite` 保持 6.4.6；`npm audit`（全部依赖）与 `npm audit --omit=dev` 均为 0；PR-2 / PR-3 均未新增任何依赖（图标与趋势图为 `Icons.tsx` / `AnalyticsCharts.tsx` 内联 SVG）。
- `npm test -- --run`：Vitest 5（jsdom 环境）+ React Testing Library；覆盖 API client（登录/会话/列表/编辑/发布 multipart 编码/进度/401/错误映射/网络错误、产品创建与令牌轮换、存储/保留策略/清理/扫尾、数据统计 `getAnalytics` 请求与缺省容错）、表单与文件校验（含产品 ID、保留策略边界、最低支持版本严格小于当前版本）、数据统计格式化与推导 helper、布局/平台 Tab/行菜单/移动壳/CSS 静态契约，以及主界面关键交互（mock `fetch` + fake XMLHttpRequest，无真实网络；含数据统计看板全场景与可访问性表格/aria-label）。
- `.github/workflows/admin-ci.yml`：在 `admin-web/**` 或 workflow 自身变更（push main / pull_request）及 `workflow_dispatch` 时运行；Node 24；步骤为 `npm ci` → `npm audit --omit=dev` → `npm audit --audit-level=high` → `npm test -- --run` → `npm run build` → `npm run check:dist`；Actions 固定为 40 位提交 SHA（`actions/checkout` v4.2.2、`actions/setup-node` v4.4.0）。
- `.github/workflows/ci.yml` 的 docker build & smoke job 中 `/p/mytoken/` 落地页断言改为 `curl -fsS -o "$SMOKE_DIR/landing.html"` 后再 `grep -qi 'MyToken' "$SMOKE_DIR/landing.html"`，避免 `set -o pipefail` 下 `grep -q` 提前退出关闭管道导致 curl 收到 SIGPIPE（exit 23）的偶发假红；失败语义（`-f`、非零退出）与响应断言内容不变。

## 构建与部署

- `npm run build` 生成 `admin-web/dist/`（`index.html` + `assets/index-<hash>.js` + `assets/index-<hash>.css` + 原样复制到 `dist/` 根的 `public/` 品牌资源），**不提交到仓库**；`scripts/check-dist.mjs` 的静态扩展名白名单与 Go `adminStaticExtensions` 由 `TestAdminStaticWhitelistMatchesCheckDist` 保持同步（新增如 `.webmanifest` 等需双方一致）；由 Dockerfile / 部署阶段构建并复制到服务端 `DIST_ADMIN_STATIC_DIR`（默认 `/usr/local/share/dist-admin`），由 Go 服务在 `/admin/` 下提供（`index.html` 与品牌资源 no-cache、带 hash 的 assets immutable）。
- 产物仅引用 `/admin/assets/*` 与 `/admin/` 本地品牌静态资源（favicon.ico、favicon-*.png、apple-touch-icon.png、manifest.json，由 `npm run check:dist` 校验）；JS 中的 `http://www.w3.org/...` 字符串为 React 内置 SVG/XML 命名空间，不产生任何网络请求；示例占位符 URL（如发布页地址 input placeholder）仅为界面文案。
- 浏览器目标：现代桌面浏览器（Chrome / Safari / Firefox / Edge），`backdrop-filter` 不可用时自动回退为不透明窗口；管理端按 1440 桌面全宽工作区优化（≥1181px 三栏 + 可拖拽分隔条、769–1180px 覆盖抽屉、≤768px 移动壳），`(pointer: coarse)` 与 ≤768px 触控目标 ≥44px。

## 已知限制（PR-2 / PR-3）

- CI / Vitest（jsdom）**不验证真实布局、视觉与设备行为**：真机触控手势、iOS/Android 软键盘弹起时 `100dvh` 与底栏/内容滚动、刘海与底部安全区 `env(safe-area-inset-*)` 实际像素、Safari/VoiceOver 朗读顺序、实际分辨率（1920/1440/1280/1181/1180/1024/769/768/390）下的横向溢出与视觉细节，需要在真实浏览器 / DevTools 设备模拟或真机上人工复核；仓库现有 CI 仅覆盖单元/集成测试与 `check:dist`（jsdom 无法测量盒模型与 CSS 媒体查询，静态契约由 `mobileCss.test.tsx` 与 `analytics.test.tsx` 的 CSS 规则断言兜底；PR-3 另以系统 Chrome headless 在 1440/1024/768/390 浅/深色自检无横向溢出与无 console error，并复核 `(pointer: coarse)` 下统计控件 44px 与趋势图首/中/末点 tooltip 日期及视口边界）。
- 统计页趋势图的悬停 tooltip 依赖 Pointer 事件（鼠标 / 触屏滑动）；键盘用户通过 `role="img"` 的 `aria-label` 汇总与 `<details>`「数据表」读取逐日数值；jsdom 单测以 mock 几何锁定指针→最近日索引（扣除绘图区边距并 clamp），真实 hover 定位与边界由 headless 自检覆盖（键盘/触屏 tooltip 交互留待后续）。
- 全屏版本详情页存在未保存更改时，点返回或按 Esc 会先弹出「放弃未保存的更改？」确认（默认焦点在「取消」，Esc/取消保留草稿，确认「放弃更改」后关闭并归还行焦点）；没有未保存更改时直接返回。返回后草稿不保留（与桌面行切换一致）；桌面 769–1180 抽屉关闭时保留表单状态。
- 离线能力仍未设计（无 service worker）；网络错误沿用现有中文错误映射与 toast/重试，不缓存数据、不伪造空态。
- 运行版本只在登录后由 `GET /api/v1/admin/session` 一次获取，不轮询；升级容器后需刷新页面或重新登录；`dev` 构建会直接显示 `dev`（不显示假的发布版本号）。
- 除统计页 `ⓘ` 已改为可点击 Popover 外，其余页面 `ⓘ` 说明与日期完整信息仍由 `aria-label` + 原生 `title` 提供，移动触屏下原生 `title` 不可见。
