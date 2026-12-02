# 共享媒体技术参数补齐

管理员在“系统任务 → 共享媒体信息补齐”中选择媒体库和每轮数量（1～200），点击“补齐一轮共享信息”。该入口使用数据库中保存的 SHA-1，不访问 OpenList、115 或媒体 CDN，也不启动 FFprobe。默认不自动执行，服务重启后不续跑。

## 文件身份与 OpenList 请求

MSG 在原有 `/api/fs/list` 响应中接收 `hash_info.sha1`，规范为 40 位大写十六进制，随文件大小写入 `media.upstream_sha1`。不逐文件调用 `/api/fs/get`，不因缺 hash 刷新目录，不调用原生 115 补查。WebDAV 列表没有 SHA-1 时继续正常扫描，只跳过共享查询。`.strm` 的 hash 属于指针文件，不用于识别目标视频。

已有影片在后续正常扫描时可补写 hash，不需要重建媒体库。同路径的大小或已知 SHA-1 改变时，旧技术参数和共享处理状态失效。上游 hash 与查重功能的采样 SHA-256 分开保存。

这里没有改变原扫描流程的请求行为：普通列表缓存过期仍可能由 OpenList 请求 115，原本的显式刷新、NFO、图片及附属 JSON 读取也可能访问上游。新增共享补齐入口不会发起这些操作；不要仅为了补 hash 运行强制扫描。

## 补齐顺序与请求预算

1. 选择缺少基础技术字段、有 SHA-1 和有效大小的 OpenList 媒体。每轮最多 200 行。
2. 按 SHA-1＋精确文件大小复用库内已有技术字段，优先采用已完成探测的同文件结果。
3. 复用持久化共享缓存；不足的身份合并为至多 1 个批量查询，同 SHA-1 只发送一次。
4. 只填空缺字段，保留现有值及 FFprobe 完成版本。写回前重新核对文件身份，变化时显示“文件已变化”。

共享查询固定使用 P115Center 的 `POST https://115server.ddsrem.com/emby_mediainfo_data/get`，请求体为 `{"sha1s":["SHA1", "..."]}`。不发送媒体路径、文件名、115 Cookie 或 token，不上传媒体信息。单实例同时仅允许一轮，共享请求超时 20 秒，两轮外部请求之间至少间隔 5 秒，不自动重试。

响应每项的 `data:null` 表示未命中；命中数据依次进行 base64、gzip、JSON 解码，并限制响应和解压大小。只接收一个 `MediaSourceInfo`，要求其 `Size` 与本地文件大小完全一致。遗漏请求项、重复/非请求 SHA-1、缺 `data`、HTTP 错误、无效格式均显式报告，不能记作未命中。

可补充时长（Emby ticks ÷ 10,000,000）、宽高、视频/音频编码、容器、总/流码率、帧率、视频 profile、HDR 类型、位深、声道、声道布局与采样率。仅接收内部视频/音频流，不导入他人的路径、ID、外部字幕、章节、播放偏好或片头片尾。部分结果不会标记为 FFprobe 探测完成；描述信息和 TMDb 等影片身份保持原有来源。

## 缓存与状态

`shared_media_info_lookups` 按 SHA-1＋文件大小记录查询状态、技术字段和时间：

- `hit`：已通过校验的技术参数，长期复用。
- `miss`：公开服务明确返回 null，7 天内复用未命中结果。
- `invalid`：大小不符、损坏或缺视频流等，7 天内保留校验失败。
- `error`：请求或协议失败，1 小时内保留错误，下一次手动处理不会立即重试。

每部影片另记录本轮状态、补充来源和检查时间；`local` 表示复用了本地同文件信息。部分命中或无可补字段的影片在 7 天内不反复进入候选。缓存命中不会访问共享服务。近期查询记录是全库记录，媒体库选择只限制本轮候选。外部请求失败仍会返回错误及本轮已处理明细，不会把失败伪装为补齐成功。

原有 `*-mediainfo.json`、`*.mediainfo.json` 附属文件发现流程同时支持单个 `MediaSourceInfo` 的数组格式，按大小校验后使用同一技术字段映射。复用现有读取流程，没有为 hash 新增目录或文件请求。

## 本地验证

```bash
go test ./internal/service/cloud ./internal/service ./internal/handler -run 'TestOpenListListGetsSHA1|TestCloudScanBackfills|TestCloudScanApplies|TestSharedMediaInfo|TestMediaProbeQueueAdminOnly' -count=1
# 工作区根目录
dev/local-dev.sh test --service msg
```

测试使用内存 SQLite、httptest 和替代 HTTP transport，覆盖单次列表预算、批量去重、本地/共享缓存复用、负缓存、校验、文件变化及管理员权限。没有真实 115/OpenList 请求；用户媒体库的命中率需在另行授权的真实环境中统计。

查询格式参考上游 MIT SDK：<https://github.com/DDSRem-Dev/p115center-sdk>。MSG 仅实现独立只读查询，不引入其上传协议或 MoviePilot 插件运行时。
