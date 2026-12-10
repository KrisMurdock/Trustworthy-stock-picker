# 行情来源与同步契约

`stock-watcher` 使用 Go 原生日线客户端，按 `market.providers` 顺序取第一个通过校验的完整窗口。默认 `tencent, sina, baostock, tushare, eastmoney`；`eastmoney` 是 AKShare `stock_zh_a_hist` 的实际上游，配置名不使用 `akshare`，以免把直接 HTTP 访问误认为运行了 AKShare 库。生产不安装 Python SDK 或额外的数据服务。

| 配置名 | 协议与接口 | 复权 | 原始成交量 |
| --- | --- | --- | --- |
| `tencent` | 腾讯 HTTP，复用原客户端和 640 根分页 | none / qfq / hfq | 沿用原协议：科创板为股，其余为手 |
| `sina` | AKShare 新浪日线上游，Go 原生 KLC2 解码与复权因子 | none / qfq / hfq | 股 |
| `baostock` | 官方 0.9.4 TCP 协议，匿名登录、压缩帧、250 根分页 | 3 / 2 / 1 映射为 none / qfq / hfq | 股 |
| `tushare` | 官方 REST `daily` + `adj_factor` | 原价；前复权乘当日因子/窗口末日因子；后复权乘当日因子 | 手 |
| `eastmoney` | AKShare 所用的东方财富日线 HTTP 接口 | fqt 0 / 1 / 2 | 手 |

Tushare 按自然年请求，以避免长窗口遇到单次条数上限；拉完各年后统一复权基准，因子缺失时拒绝窗口。BaoStock 按自然年独立登录并查询，每页最多 250 根，分帧读取并解压，结束或取消时关闭连接；停牌合成行不参与分析。小分页用于降低公共端点大响应截断与长跨度分页超时的影响。东方财富单窗口请求最多 6000 根，达到条数上限视为可能截断而拒绝。

## 配置与凭证

```yaml
market:
  providers: [tencent, sina, baostock, tushare, eastmoney]
  request_interval: 1s
  tushare_token_env: TUSHARE_TOKEN
```

Token 仅从 `TUSHARE_TOKEN` 读取。未配置时跳过 Tushare；若它是唯一来源，则配置校验失败。配置实际 Token 的私有 `.env` 不入库；`make run` 已支持加载该文件，systemd 使用 `EnvironmentFile`，Docker Compose 使用同一份根 `.env`。使用 `./bin/stock-watcher check` 可查看 `market_sources`，该检查确认配置与存储可用，**不探测远端权限或网络**。

默认端点：

- 腾讯：`https://proxy.finance.qq.com/ifzqgtimg/appstock/app/newfqkline/get`
- BaoStock：`public-api.baostock.com:10030`，需要可出站访问该 TCP 端口。
- Tushare：`https://api.tushare.pro`
- 东方财富：`https://push2his.eastmoney.com/api/qt/stock/kline/get`

可使用 `STOCK_WATCHER_MARKET_*_ENDPOINT` 和 `STOCK_WATCHER_MARKET_BAOSTOCK_ADDRESS` 覆盖端点。HTTP 端点只接受 HTTPS，回环地址允许 HTTP 供本地测试；禁止 URL 内嵌凭证、查询参数和重定向。所有响应体、TCP 解压和页数都有大小上限，供应商原始错误正文不写日志。

### 全市场财务估值附加来源

- 收盘价：读取 `all-market.db` 中 `daily_bar.adjust='none'` 的最新日线，并要求 `trade_date` 等于扫描信号日；前复权价格不参与财务估值。
- 财务快照：逐只股票请求新浪 `https://finance.sina.com.cn/realstock/company/<code>/jsvar.js`，只解析 TTM EPS、前一年 EPS、每股净资产、四季度净利润、总股本和上市状态。请求受 `market.request_interval` 全局限速，全市场扫描通常需要数十分钟。
- 行业快照：配置 `TUSHARE_TOKEN` 后调用 Tushare `stock_basic` 的 `list_status=L`，读取 `ts_code,name,industry`，仅用于区分金融/非金融估值边界。该接口失败或 Token 缺失时仍可扫描，但文章必须展示行业覆盖率下降；行业标签不是历史 PIT 数据。

该链路是财务研究观察，不是行情回退或推荐门槛；方法和排名见[全市场低估值观察](low-valuation.md)。

## 回退与数据一致性

1. 同一窗口依次尝试来源，每个来源尝试一次。单请求超时由 `request_timeout` 控制，每源间隔由 `market.request_interval` 控制；多页请求同时受 `market.attempt_timeout` 和调用者取消信号控制。冷却中的来源暂时跳过，详见下文。
2. 校验股票代码、日期、正价格、OHLC、成交量、复权字段、日历和历史覆盖。HTTP 成功但数据不可用同样回退。
3. 前复权/后复权窗口完整刷新。不复权增量只在来源、单位、复权字段及重叠日线全部一致时合并；切换来源或发现重叠修订会完整回补。
4. 复权分析窗口与十年原始窗口分别回退，各自记录实际来源。不会把一个窗口内的部分日期从不同来源拼接，也不会平均多个来源的价格。本次不进行多源交叉验证。
5. 单只股票尝试全部来源后仍失败时，记录并跳过，继续同步后续股票；包括网络超时、限流、权限不足和数据校验失败。整轮结束后保存有效数据；推荐同时要求十年完整性覆盖率默认 95% 和当日可分析比例默认 90%。任务取消、整体截止时间到期或共享盘出错则立即停止，不当作单股失败跳过。
6. 取消、超时与连接关闭可验证；共享盘出错不通过替换来源重试，不落到服务器本地磁盘，不因回退发送额外飞书消息。

腾讯当日日线使用不指定结束日期的最新窗口，避免历史日期查询在收盘后仍只返回上一交易日；解析结果仍限制在请求日期内。供应商额外附加当日行时，仅保留请求根数的最新窗口，历史分页继续按明确日期查询。是否可以使用当日日线仍由上层收盘时间与完整性检查决定。

历史 JSON 保持 `schema_version: 1`、UTF-8、ISO 日期和 `volume_unit: provider_raw`，`source` 支持表中五个允许值，`data_field` 仍是 `day/qfqday/hfqday`。当前框架使用 SQLite schema 6，写入入口自动迁移 schema 2/3/4/5，不需要清空库。入库时分别保留原始量和按来源换算的股数；历史读取拒绝来源或复权字段不一致的混合窗口。旧版本只识别腾讯，回滚旧二进制前需要恢复相应旧数据快照。

`/api/dashboard` 新增 `stocks[].source` 与 `stocks[].bar.volume_shares`，兼容原有 `volume` 字段。网页股池表以股显示并排序；日 K 显示原始量，并明确标注来源及股/手。

## 十年完整性、停牌状态与交易日历

完整不等于“缺少日线就补一根”。`stock-watcher` 的完整性定义是：从 `max(上市日, 截止日前十个自然年)` 到 `as_of` 的每个交易所交易日，都必须有真实日线，或有权威来源明确标记当日停牌。状态数据只解释缺失日期，绝不生成、补写或改写 K 线；来源说“交易”但没有日线时仍记为缺口。

状态来源与价格来源独立：

- 停牌状态：BaoStock `tradestatus` 为主，能逐日给出 `traded/suspended`；Tushare `suspend_d` 为备用，只提供停复牌事件；两者都不可用时，新浪完整日线与上证指数交易日共同推导 `sina_daily` 覆盖。
- 交易所日历：BaoStock `query_trade_dates` 为主，Tushare `trade_cal` 为备用；缓存到 `market_calendar`，不把周一至周五当作交易日。状态推导只使用已缓存或已确认的交易日，不自行把工作日当交易日。
- 冲突时 fail closed：任一来源明确说交易，就不能记为停牌；只有至少一个来源明确停牌且没有来源说交易，才记为 `suspended`。其余冲突或未知记为 `unknown`，按缺口隔离，不放宽门槛。

首次升级或新建数据库后必须显式执行一次全量状态回填；未完成时 `sync`/`run` 拒绝发布推荐：

```bash
./bin/stock-watcher status-backfill -as-of YYYY-MM-DD
./bin/stock-watcher status-audit -as-of YYYY-MM-DD
```

之后每轮同步只增量刷新最近 `sync.status_refresh_days` 天，默认 30 天；也可手动执行 `status-refresh`。刷新失败会切掉对应的旧覆盖区间，保留区间两侧仍然有效的覆盖，并让下一轮同步拒绝把过期状态当成完整答案。`status-audit` 使用只读连接，输出每只股票的交易会话数、停牌数、缺口数、完整性和当日可分析状态。完整源会整段替换旧状态并建立覆盖；仅有 Tushare 稀疏事件时只按日期合并状态、把该区间标为 `partial` 并撤销旧的完整性声明，因为稀疏源没有返回的日期不能证明当天交易。

SQLite schema 5 新增 `session_status`、`status_sync`、`market_calendar`、`calendar_sync`，并在 `stock_sync` 保存 `analyzable/sessions/suspended/gaps`；schema 6 为 `report_archive` 增加 `as_of`、`generated_at`、`schema_version` 和查询索引，用于复盘页按报告日期列出修订。十年完整性覆盖率按完整股票数除以股池计算，默认门槛 `sync.min_coverage_pct: 95`；当日可分析比例默认 `sync.min_analyzable_pct: 90`。`as_of` 当日停牌属于 `complete_not_analyzable`：保留在十年完整性覆盖率和看板中，但不进入报告、排名或推荐。复权与不复权窗口仍独立采集、独立落库；前复权失败时，即使不复权十年历史完整，也只显示隔离原因，不能把原始数据当成可分析推荐。

## 验证与参考

`make sources-smoke` 使用本地 HTTP/TCP 模拟服务验证 CLI 初始化、来源回退、复权、SQLite、缺 Token、权限与限流；取消、超时和分页由 Go 集成测试覆盖。容器模式可运行 `python3 tests/sources_smoke.py --image stock-watcher:<提交 SHA>`。测试只使用临时目录和测试 Token，不触达生产共享盘或飞书。

- [BaoStock 官方发行包](https://pypi.org/project/baostock/0.9.4/)：TCP 协议参考官方客户端 `loginout.py`、`history.py`、`socketutil.py`，未引入 Python 运行时。
- [Tushare HTTP 调用](https://tushare.pro/document/1?doc_id=40)、[daily](https://tushare.pro/document/2?doc_id=27)、[adj_factor](https://tushare.pro/document/2?doc_id=28)。前后复权的接口权限与账户额度以官方说明为准。
- [AKShare 东方财富客户端源码](https://github.com/akfamily/akshare/blob/main/akshare/stock_feature/stock_hist_em.py)：Go 客户端按同一上游协议实现，实际来源命名为东方财富。

## 分钟数据

实时分钟路径与本页的日线回退链独立。生产轮询通过 Go 直接访问腾讯 `appstock/app/kline/mkline`，请求 `m5`；15/30/60 分钟从原始 5 分钟线按沪深交易时段聚合。腾讯分钟接口不可用时保存失败状态，保留已保存数据，并在下一轮重试；BaoStock 只用于离线历史补全，不冒充实时分钟回退源。

原始价格不复权；时间为 Asia/Shanghai 的周期结束时刻，当前形成中的一根允许保存并明确标注，后续轮询覆盖更新。校验代码、顺序、唯一时间、交易时段、OHLC、有限数值和成交量；不补造缺根、不跨午休聚合、不把腾讯与 BaoStock 的重叠时间戳混合覆盖。日线的来源顺序不套用到实时分钟轮询。

分钟路径复用 `request_timeout`，使用单独的 `intraday.request_interval` 限速；每股每轮一次请求，最多 `intraday.workers` 个并发，取消会中断网络、排队和数据库写入。HTTP 403/429、超时或无效响应只记录稳定错误原因，不输出原始响应；有效但落后的数据标为 stale，缺根或最后一根待确认标为 partial，均不计作盘后校准成功。供应商返回较旧窗口不会删除本地已观察到的更新 K 线。

默认盘中 1 分钟轮询、15:10 全日校准，非交易时段失败/不完整股票每 5 分钟重试。初次/校准最多请求 640 根，盘中请求 64 根；超出历史窗口的缺口不能靠该接口补齐。盘后校准要求当前交易日完整的 48 根已完成 5 分钟线，停牌或上游缺根股票会保持未完成状态。分钟同步成功不代表日线推荐覆盖率满足要求。

历史 5 分钟补全使用 `backfill-minutes`：

- BaoStock 按完整请求区间顺序分页，历史分钟每页请求 400 根；每页使用独立 TCP 会话，网络/限流错误按 1s、2s 退避重试，避免公共端点在长连接连续分页后断连。400 根是实测可稳定返回的最大页大小，500 根会被公共端点重置连接。
- `-provider auto` 在请求范围不超过 104 个完整交易日时使用新浪 5 分钟接口，否则使用 BaoStock；也可用 `-provider sina` 或 `-provider baostock` 显式指定。新浪单次最多返回 5001 根，覆盖约 104 个完整交易日，不能用于更长窗口。
- 默认回补配置日历内最近 200 个交易日；`-from`、`-as-of`、`-codes` 可缩小范围。两家成交量都以“股”返回，写入前按腾讯原始口径换算：科创板保留股数，其他板块除以 100 转为手，保证跨补数边界的量比特征连续。
- 导入只插入缺失的 `(code,end_unix)`，不删除、不覆盖腾讯已保存的重叠分钟；重叠 OHLC/成交量差异计入 `overlap_mismatch`，不会静默混源。所有历史 bar 标记为已完成，不补造停牌或缺根。
- 某个交易日实际有成交但少于 48 根（例如盘中临时停牌）时报告 `partial_sessions`，不补造缺根；只有整日没有数据才计为 `missing_sessions` 并使命令失败。
- 建议先把 `STOCK_WATCHER_DATA_DIR` 指向独立 staging 目录并执行 `init`，再运行 `backfill-minutes`；此阶段生产 `run` 可继续运行。合并到生产前必须停止 `run` 释放 `.stock-watcher.lock`，再执行 `backfill-minutes -import-from <staging-data-dir>`。`-reference-dir <production-data-dir>` 可用于 staging 断点续跑：按生产日线日期跳过已完整覆盖的股票。

## 新浪备用日线与故障源保护

新增 `sina` 原生 Go 客户端，对应 AKShare 的 `stock_zh_a_daily` 上游。直接读取
`https://finance.sina.com.cn/realstock/company/<code>/hisdata_klc2/klc_kl.js`，
在 Go 内解码 KLC2 日线；前/后复权分别读取 `qfq.js`、`hfq.js`，按日期匹配因子，
前复权除以因子，后复权乘以因子，OHLC 保留两位小数，成交量为股。
不运行 Python、JavaScript 引擎或外部数据服务，也不执行响应中的代码。
未知编码、缺失/非法因子、错误股票标识、截断和无效 OHLCV 均触发回退。
新浪返回上市以来的完整流，客户端保留请求窗口及边界锚点；不能用返回的首日直接推断上市日期。

状态回退复用同一公开 K 线接口：`sh000001` 的日线提供交易所交易日，个股完整日线提供实际成交日；交易日存在但个股日线缺失时记录为停牌。新浪历史被截断、索引未覆盖请求窗口、日期重复或日历不完整时拒绝该窗口，不能把未知当成停牌。该来源的覆盖标记为 `Full`，并仍与 BaoStock/Tushare 的显式答案按 fail-closed 规则合并。

新的默认顺序为 `tencent → sina → baostock → tushare → eastmoney`。
**已有配置显式写了 `market.providers` 时不会自动插入来源**，需在合并部署时修改该列表：

```yaml
market:
  providers: [tencent, sina, baostock, tushare, eastmoney]
  request_interval: 1s
  attempt_timeout: 60s
  failure_threshold: 3
  failure_cooldown: 5m
```

- `attempt_timeout` 限制同一来源整个窗口的网络用时，包括分页、增量失败后的全量请求；允许 10 秒至 5 分钟，默认 60 秒。源内预算到期可回退；调用者取消或整体超时仍立即中止。共享盘读取使用调用者上下文，磁盘故障不会被改写成行情源超时。
- 连续网络、限流或可重试服务错误达到 `failure_threshold` 后，整个日线实例暂时跳过该来源。阈值允许 1–20，默认 3；`failure_cooldown` 允许 1 分钟至 1 小时，默认 5 分钟。
- 冷却到期仅放行一个恢复探测；再次失败继续冷却。有效响应或单股数据校验错误会清除网络失败计数；历史不足、停牌缺口不算整个源不可用。冷却状态仅在进程内，重启后重新探测。
- 日志记录每次失败耗时、进入冷却与恢复时间；隔离股票保留各来源原因，不再只显示泛化的 `invalid_data`。没有任何来源可用时继续下一只股票，整轮保存通过校验的数据，推荐仍须满足 95% 门槛。

`source: sina` 与现有 schema 兼容，无数据库结构迁移；SQLite 中原始量和股数一致，网页显示“新浪 / 成交量单位：股”。回退到不认识 `sina` 的旧二进制前，应恢复匹配的数据快照。分钟数据仍使用独立的腾讯路径，本次新浪接入只覆盖日线。

解码回归使用公开历史响应与独立参考解码器生成的全字段摘要；测试不依赖网络。
`make sources-smoke` 额外覆盖新浪回退、复权、空库写入和已有库增量更新；
`make dashboard-smoke` 验证真实浏览器中的新浪来源与成交量单位。

参考：[AKShare 新浪日线实现](https://github.com/akfamily/akshare/blob/main/akshare/stock/stock_zh_a_sina.py)、
[编码参考](https://github.com/akfamily/akshare/blob/main/akshare/stock/cons.py)。

### 2026-10-16 服务器实测

以已收盘的 2026-10-15 为截止日：新浪对全池 104 只股票的 `none/qfq` 共 208 个窗口均返回通过 OHLCV、日期和复权解析校验的数据，最新日均为 10 月 15 日；单窗口耗时中位数约 1.51 秒，最大 3.71 秒（含每秒一次的限速等待）。另对 10 只代表股票重复请求三轮，30/30 成功；对 5 只股票最近 20 根 `none/qfq` 与腾讯交叉核验，OHLC 一致，统一股数最大差异 49 股。后复权另抽样 5 只，均通过解析校验。

同期东方财富按 AKShare 当前源码参数重复 3 次，均在连接阶段被重置；加常见请求头也没有改善。故选择增加独立的新浪上游，而非把同一东方财富请求再包装为 AKShare。

这是一台服务器在有限时段的观测，不代表公共接口长期可用性承诺。208 个窗口的成功也**不等于推荐覆盖达标**：其中 44 只股票返回的历史不足十年，需要独立核对上市日期，或确认是否存在缺失历史。当前同步已加入下述自动上市日期校验，旧观测不代表新规则的整池验收结果。不得直接把供应商首条日线当作上市日期，亦不得为发布推荐而降低 95% 门槛。

## 上市日期与十年历史边界

每只股票下载价格前，按以下顺序确认上市日期：

1. 股池中已核实的 `listed_from`，可覆盖自动结果。
2. `<data_dir>/metadata/listings/<code>.json` 中已校验的上市日期缓存。
3. 新浪发行资料的“上市日期”字段，默认地址为 `https://vip.stock.finance.sina.com.cn/corp/go.php/vISSUE_NewStock/stockid/<数字代码>.phtml`，可通过 `market.listing_endpoint` 覆盖前缀。

查询独立于 `market.providers` 的价格来源顺序，不需要 Token，使用纯 Go 解析 UTF-8 / GB18030 页面，并核对标题中的证券代码和唯一的上市日期字段。发行日期、首条 K 线日期均不能替代上市日期。示例：[联讯仪器发行资料](https://vip.stock.finance.sina.com.cn/corp/go.php/vISSUE_NewStock/stockid/688808.phtml)。

以已收盘日为截止日，不复权历史的请求起点为 `max(上市日期, 截止日前十个自然年)`；闰年 2 月 29 日向前十年时取 2 月 28 日。例如截止 2026-10-15，2002-04-09 上市的股票从 2016-10-15 起下载，2026-04-24 上市的从 2026-04-24 起下载。上市日晚于截止日时跳过，不请求上市前价格。旧的更早日线不主动删除，休市边界仍可保留之前一根日线作覆盖锚点。新浪端点返回完整历史流，Go 客户端在解码后按请求窗口截取；服务端不能按日期裁剪，因此这项规则限制的是同步窗口，不保证上游传输字节数随之减少。

`daily.history_days` 仍兼容 90–7300 天配置，有效分析起点同样不早于上市日和十年前，不再因超长分析窗口扩大原始下载跨度。交易所日历、停牌状态、分页完整性、十年完整性门槛和当日可分析门槛继续生效；上市日期正确不代表后续行情必然完整。

元数据使用版本 1 JSON，保存证券代码、ISO 上市日期、实际来源 `sina_ipo` 和带时区的抓取时间；重启后复用，不随日线重复查询。日期为固定事实，不定时过期；需要纠正时优先配置已核实的 `listed_from`，或停止写入进程后移除对应缓存再重新查询。缓存错误版本、代码不匹配、内容损坏、共享盘读写失败均中止同步，不能退回服务器本地目录。

元数据请求复用 `request_timeout`、`market.request_interval`，采用独立的 `sina_listing` 故障计数，连续可重试错误达到 `failure_threshold` 后按 `failure_cooldown` 冷却，不影响新浪价格源。单票查询超时、403、无效页面或冷却时记录 `listing_lookup` 隔离原因并继续；已有缓存或显式日期的股票仍可同步。任务取消立即停止。`make sources-smoke` 在真实 CLI 和临时 SQLite 上验证首次查询、缓存跨进程复用、权限失败跳过、旧数据保留；容器模式使用同一组断言。

2026-10-16 使用 Go 客户端逐股查询现有 104 股，104/104 获得有效上市日期；以 2026-10-15 为截止，44 股不足十年、60 股已满十年。44 股的上市日期与此前独立采集的原始历史首日一致。此检查验证上市元数据及边界归因，不替代完整同步、停牌缺口与推荐门槛验收。

A 股分钟线使用腾讯原生 5 分钟源，15/30/60 分钟由相同原始序列聚合；日线多源回退不覆盖分钟线。请求／展示上限为最近 640 根，研究按日期区间读取本地已积累数据（最多 20 年），不会补出未曾下载的分钟历史。实验整体快照仍有 32 MiB 编码上限，超过时明确拒绝；长范围研究应缩小股池或已同步的分析窗口，不能把截断数据当作完整输入。`/api/status` 明确显示分钟来源及及时更新的股票数；不能把日线健康当成分钟源健康。港股通分钟链路独立，见下文。

## 全市场日线（sync-all）

`sync-all` 使用与生产股池同步相同的 `market.Sources` 抓取日线，但证券发现、存储和发布完全独立。证券发现读取新浪 `Market_Center.getHQNodeStockCount` 与 `getHQNodeData` 的 `sh_a`、`sz_a` 节点，逐页校验总数后合并；只接受 `sh60xxxx`、`sh68xxxx`、`sz00xxxx`、`sz30xxxx`，过滤名称以 `ST`、`*ST`、`SST`、`S*ST` 开头的风险警示股和名称含“退”的退市整理股，不包含北交所、B 股、基金和指数。过滤只依据列表中的当前名称，并会先剥离除权除息日的 `XD`/`XR`/`DR` 临时前缀；不回溯历史 ST 状态，因此曾经戴帽但当前已摘帽的股票仍会纳入其历史行情。

每只股票保存截止日前十个自然年的不复权日线，以及 `daily.history_days` 的前复权窗口；后续不复权同步重抓最近 30 天重叠窗口，来源或重叠价格不一致时完整回补。数据写入 `<data_dir>/all-market.db`，使用独立 `.all-market.lock`，不读取或写入 `market.db`，不生成报告、不发送通知。新浪列表不提供上市日期，首次下载按请求的十年窗口执行，实际首根 K 线由上市日期和上游可用历史决定；该库不能替代生产报告对十年完整性、停牌状态和覆盖率门槛的校验。

腾讯分页在部分长期停牌股票上可能把窗口截到停牌后的首日并报 `historical coverage incomplete`；`Sources` 会回退到新浪并继续该股票，生产股池同步路径不受影响。

## 港股通日线（sync-hk-connect）

`run` 默认在进程内调度港股日线：周一至周五 18:50（北京时间）后执行，启动时检查最近已到期的工作日并补跑；港股休市由恒生指数日线确认。单轮使用 3 个 worker、24 小时总时限和至少 1 秒的请求间隔，日线同步或启用的观察快照生成失败时从 5 分钟开始退避，最长每小时重试，且不阻断 A 股监控。重启后会重新检查全池，已完成股票按原有断点规则跳过；不可用或未知的日历不会伪造成交易日。若库中任一原价或前复权日线已晚于待补日期，则保留较新数据并退避，不用旧日期替换；下一定时窗口再确认。`STOCK_WATCHER_HK_SYNC_ENABLED=false` 可关闭自动日线同步，手工 `sync-hk-connect` 不受此开关影响；旧港股日线 timer 必须停用，不能与新循环并行调度。

`sync-hk-connect` 同步当前港股通股票快照，口径独立于沪深 A 股全市场。证券发现优先读取新浪 `hgt_hk`、`sgt_hk` 港通板块并合并去重，再批量读取腾讯行情类型，只保留 `GP` 股票并剔除 `GP-FUND` 等 ETF/产品；当新浪列表不可用时回退东方财富 `b:DLMK0146,b:DLMK0144` 港股通股票行情页。按 2026-11-02 的实测，新浪原始 698 个证券中股票为 667 个、ETF/产品为 31 个，与东方财富股票板一致。两条路径都按当前股票列表处理，不提供历史逐日成分，也不会因为股票后来移出港股通而删除已保存历史。

代码统一保存为 `hk00700` 形式；名称来自当前港股通列表。日线只来自腾讯港股公开端点，主端点为 `https://ifzq.gtimg.cn`，备用端点为 `https://proxy.finance.qq.com/ifzqgtimg`；不复权与 `daily.history_days` 前复权窗口通常分别保存为 `day`、`qfqday`，成交量为腾讯港股原始股数。腾讯不同域名和路径会间歇返回 501，客户端对网络错误、429 和 5xx 最多重试 6 次，并在主备端点间轮换、指数退避。腾讯复权端点一次请求 300 行以上时可能命中尚未包含当日行的旧缓存，因此 QFQ 固定按 100 行向前分页；不复权仍按 1000 行分页。若股票没有复权因子，腾讯复权接口会返回 `day` 且同日 OHLCV 与普通日线一致，此时仍按 `adjust=qfq` 保存并记录实际的 `data_field=day`，不伪造成 `qfqday`；请求 1000 行时上游还可能返回 1001 行，客户端接受这一行上浮，最终按请求窗口裁剪。默认截止日不套用 A 股日历，而是用 `hkHSI` 恒生指数日线推导最近一个 16:00 后已完成的港股交易日；显式 `-as-of` 也必须是已完成的港股交易日。

每只股票保存截止日前十个自然年的不复权日线，以及 `daily.history_days` 的前复权窗口。后续不复权同步重抓最近 30 天重叠窗口，来源或重叠价格不一致时完整回补；前复权窗口每轮完整刷新。数据写入 `<data_dir>/hk-market.db`，使用独立 `.hk-market.lock`，不读取或写入 `market.db`。完整同步后，按与 A 股日线趋势相同的均线、量比、MACD、RSI、日涨跌幅和综合分门槛独立筛选港股通股票，最多保留 `hk_connect.top_n` 只，并把确定性快照写入 `recommendation` 表；目标日优先取未来港股会话，上游未来日历为空时回退到下一工作日并跳过周末。该步骤不调用 A 股初筛、精排模型或成交模拟。`sync-hk-connect` 本身不发送消息，常驻 `run` 或 `once` 读取最新快照后生成独立《港股通精选》公众号稿，投递到 `hk_connect` 路由。新浪列表不提供上市日期，首次下载按请求的十年窗口执行，实际首根 K 线仍由上市日期和上游可用历史决定；日线同步不触发港股分钟采集，不能据此声称分钟历史完整。

## 港股通分钟数据（sync-hk-minutes）

港股分钟采集默认关闭，与港股日线、A 股分钟采集、推荐和消息投递独立。启用 `STOCK_WATCHER_HK_INTRADAY_ENABLED=true` 后，`run` 在港股交易时段轮询；`sync-hk-minutes` 可按当前港股通股票快照手动采集或补采。证券发现仍使用新浪列表及腾讯类型校验，失败时回退东方财富港股通股票板；只接受 `hk` 加五位代码，不追溯历史成分。

唯一分钟源为东方财富港股不复权原生 5 分钟线，代码映射为 `116.<五位代码>`，成交量保留 `provider_raw` 原值，不假定股数或手数。每次请求的起止日均包含在内，相差最多 62 个自然日，且必须位于配置的半日市日历覆盖内；未指定日期时首次请求最近 30 天，之后至少重取最近 7 天及窗口内未解决缺口。上游可返回截断或空窗口，本地逐交易日核对已经到期的 5 分钟时段，缺根、停牌、无成交或上市前等无法确认的情况一律不补造。历史窗口长度、分页、限流、复权修订及全股池覆盖没有生产验证；当前没有 1 分钟线，不能将补采命令成功或日线完整理解为多年分钟历史完整。

2026-11-02 在隔离的非 CIFS 临时目录运行真实 CLI，对 `hk00700` 使用真实 HTTPS 上游补采 2026-10-29 至 2026-10-30，结果为 `complete`、132 根 5 分钟线。随后对同一端点发起当日单股请求时 TLS 连接被重置；这只是单股、两日的本地观察，不能证明生产网络可用、来源稳定、全股池可用率或历史深度。

交易日由腾讯恒生指数日线确认，交易时段按北京时间 09:30–12:00、13:00–16:00，正常日会在收盘后继续校准至 17:00；已配置半日市只到 12:20。午间和收盘末根在结束 10 分钟后才标记完成；集合竞价是否完整包含于来源末根仍需在生产核验。默认半日市覆盖仅为 2026 年，日期依据[港交所 2026 年证券市场公告](https://www.hkex.com.hk/-/media/HKEX-Market/Services/Circulars-and-Notices/Participant-and-Members-Circulars/SEHK/2025/ce_SEHK_CT_075_2025.pdf)；覆盖过期、缺配置或恒生指数无法确认当日时不会把未知当作开市，需维护覆盖区间及全部半日市日期。采集失败保留已有线，记录 `failed` 与未解决区间；缺根记录 `partial`。未解决区间是保守包络，窄范围成功不会掩盖旧缺口，按区间边缘分段成功可逐步缩小；超过单次请求上限的缺口需要分段补采。

只保存 5 分钟基线，在读取时按实际交易分钟数派生 15/30/60 分钟，缺失基线的历史聚合不输出。60 分钟可跨午休，正常日末根和半日市末根可能仅含 30 个交易分钟。`GET/HEAD /api/hk-intraday?code=hk00700&period=5|15|30|60` 返回最近最多 640 根、来源、复权口径、原始成交量和同步状态；数据、半日市配置冲突或日历覆盖不足时返回 503，未知股票返回 404，非 GET/HEAD 返回 405。状态 `ok` 不含未解决区间，`partial`/`failed` 及 `unresolved_from`、`unresolved_through` 表示仍需排查；`missing_bars` 只描述最近一次窗口，不等于完整历史缺口数。当前没有港股分钟图表、策略接入或分钟备用源。

分钟表 `intraday_bar`、`intraday_sync` 存在独立 `hk-market.db` schema 3，与日线共用 `.hk-market.lock`；港股日线或分钟首次写入时会事务迁移 schema 2。与 `market.db`、A 股分钟线隔离。旧写程序不支持 schema 3，回滚须停写并恢复升级前的完整数据库备份；不要在迁移后直接用旧写程序打开。日线同步与分钟采集不能同时持有港股写锁，手工补采前应停掉争用的常驻分钟采集或等待其退出。

## 指数与板块市场环境

默认同步还会并发采集 5 个核心指数（上证指数、深证成指、创业板指、沪深 300、科创 50）和东方财富板块列表可发现的全部行业/概念板块。指数使用腾讯日线；板块代码来自东方财富 `m:90+t:2`（行业）与 `m:90+t:3`（概念）列表，日线使用东方财富板块 K 线。板块代码不是可交易股票代码，只写入独立的 `<data_dir>/context.db`，不会进入股池、选股或推荐。

`/api/market-signal` 和 `stock-watcher market-signal` 只读取该库中的 `sh000001`、`sz399006` 日线、可选 `context_minute` 5 分钟线、`context_minute_30` 30 分钟线、可选 `context_korea` 韩国日线和 `context_hang_seng` 恒生指数日线，按截止日重训方向模型；它们不增加行情源、不写数据库，也不把指数信号混入选股排名。`sync-index-minutes` 使用新浪原生 5/30 分钟线补采指数缓存：5 分钟线通常覆盖最近约 100 个完整交易日，30 分钟线通常覆盖最近约 625 个完整交易日。`sync-korea-context` 使用 Naver 日线接口补采 KOSPI/KOSDAQ；`sync-hang-seng-context` 使用腾讯接口补采恒生指数日线，仅服务于下午影子模型。Naver 分钟接口只保留最近约 4 个交易日，`sync-korea-minutes` 因此只做前向采集并写入 `context_korea_minute`，默认随市场环境同步执行；在积累足够独立交易日之前不进入预测。口径与当前验证结果见[指数方向信号](market-signal.md)。

- 首次发现某个板块时最多回补 `market_context.history_limit` 根日线；后续只请求最后日期附近的增量窗口。
- 板块可能同时属于行业和概念，`category` 保留为 `industry,concept`，统计时不去重为单一类型。
- 股票同步与市场环境同步共享同一轮 `sync`/`run` 调用并并发执行；指数或板块失败不会回滚已保存的股票行情和报告，`context_sync` 会记录 `complete/partial/failed` 与错误类别。
- 只读取截止已完成交易日的数据；缺少当日行情的标的会保留实际最后日期并在复盘页标记为陈旧，不用旧数据冒充当日快照。

个股停牌现在由独立状态源解释，但未知、冲突或来源不可用的日期仍按缺口隔离，不能因“可能停牌”而放宽完整性验证。状态源不可用不会伪造 K 线，也不会把旧状态当成本轮成功；分钟备用源不在本轮范围内。

## 资讯与公告来源

资讯域与行情链路物理隔离，写入独立 `<data_dir>/news.db`（schema 1）和 `.news.lock`。股票列表包含沪深 A 股与当前 ST 名称，排除退市和北交所；板块与资讯抓取失败不会阻断日线、分钟线、推荐报告或消息投递。网页和 `/api/news/*` 只读，GET/HEAD 以外返回 405，响应使用 `no-store`。

| 数据 | 来源与协议 | 作用 |
| --- | --- | --- |
| 股票范围 | 新浪沪深 A 股列表 `sh_a`、`sz_a`，先读总数再分页 | 维护全市场代码、名称与交易所；保留 ST，排除退市和北交所 |
| 行业/概念板块 | 东方财富 `m:90+t:2` 与 `m:90+t:3` 列表，`b:<BK代码>` 成分股分页 | 建立板块与股票的多对多关系；行业默认主视图，概念作为筛选 |
| 个股资讯 | 腾讯 `type=2` 资讯接口 | 标题、摘要、来源、发布时间、链接和稳定 `source_id` |
| 公告 | 腾讯 `type=0` 公告接口 | 与资讯共用分类、去重和股票链接流程 |

- 端点只接受 HTTPS 或回环 HTTP，禁止内嵌凭证、查询参数和 Fragment；请求带固定 User-Agent/Referer，响应体和页数有上限。
- 股票列表、板块和资讯共用 `news.request_interval`；单请求受 `news.timeout` 限制，抓取并发受 `news.workers` 限制。连续失败不会无限重试，单股失败按 `partial` 记录。
- 增量游标按“股票 + 类型 + 来源”保存最近发布时间；非 `-full` 轮次从游标继续，遇到早于游标的页面后停止翻页。`-full` 忽略游标，按历史窗口完整抓取。
- 同一来源/`source_id` 幂等更新；内容哈希用于跨来源去重。`news.retention_days` 到期后清理过期 `stock_signal`、`sync_run`、`llm_cache` 和无引用的 `article`。
- 规则分类先做标题/摘要关键词、事件类型、重要度、时效衰减和来源可信度打分；LLM 只做标签、归因和摘要，必须引用输入原文并通过股票、文章 ID、极性与证据校验。未配置模型、调用失败或预算耗尽时保留规则结果，状态分别记为 `rules`、`rules_budget` 或规则兜底。
- 排序由确定性规则完成：利好分、利空分、净分分别聚合；详情页按 `history_days` 窗口展示 Top3/5/10 证据。机会分和历史统计不是成功概率或收益承诺。
- 首次同步通常需要遍历全市场，耗时取决于上游限速和股票数量；可用 `-codes`、`-limit` 做小范围验证。`news-status` 只读返回股票、板块、文章、信号和最近运行状态。
