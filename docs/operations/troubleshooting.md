# 故障排查

[手册目录](../installation/README.md) · [Ubuntu 安装](../installation/server-linux.md) · [SSH 隧道](../installation/ssh.md) · [安全配置](security.md)

## 先确认问题在哪一侧

先在服务主机执行，再在客户端执行同一组命令。Windows 使用 `curl.exe`，备用隧道在客户端把 `7777` 换成 `17777`。

```bash
curl -fsS http://127.0.0.1:7777/api/v1/health
curl -sS -o /dev/null -w '%{http_code} %{content_type}\n' http://127.0.0.1:7777/
```

Windows 第二条命令的 `/dev/null` 换为 `NUL`。两端都能访问时核对 `data.installation_id`。若不同，先确认端口指向，暂不输入凭据。

| 现象 | 下一步 |
| --- | --- |
| 下载链接失效、找不到安装包 | 登录 GitHub，找成功的 Build，查看 Artifacts。过期后需要新构建。CI 作业没有安装包。 |
| `Exec format error` 或系统拒绝打开 | 核对操作系统、CPU 架构和校验值；未签名测试包可能被系统拦截，无法确认来源时停止安装。 |
| 服务器本机连接被拒绝 | 检查进程、监听端口和目录权限。Ubuntu 用 `systemctl status luwu.service --no-pager` 和 `sudo journalctl -u luwu.service -n 50 --no-pager`。 |
| 地址已占用 | Ubuntu 用 `ss -ltnp` 查看监听者。Mac 用 `lsof -nP -iTCP:7777 -sTCP:LISTEN`。不要停止未知进程。仅客户端端口冲突时用备用隧道。 |
| 数据目录已被占用 | 确认前台进程与后台服务是否同时运行。正常关闭原实例，保留锁文件。 |
| 服务器正常，客户端失败 | 检查 SSH 是否在线、服务主机是否正确、转发是否获准。本机端口和 Electron 参数须一致。 |
| 健康正常，首页 503 | 可能使用了未嵌入页面的开发构建。换用同平台带 Web 的官方仓库构建包。 |
| 403，Host 或 Origin 被拒绝 | 直接访问回环 HTTP 地址。去掉改写请求头的代理，不扩大允许来源。 |
| 401 或登录凭据被拒绝 | 引导凭据单次使用：首次安装的启动凭据在首次会话建立前有效，之后与 `luwu bootstrap` 签发的都是 30 分钟；配对凭据 5 分钟。丢了就用 `luwu bootstrap --data-dir DIR` 现取一张，或从有效会话重新配对。普通重启不会让已登录的端掉线。 |
| Electron 离线，浏览器正常 | 先核实浏览器地址与端口，完全退出已有单实例，再用相同目标启动客户端。 |
| 登录后某个对象找不到 | 已归档对象默认不出现在清单里：打开对应清单的「显示已归档」开关；任务页只把未归档项目放进项目下拉（当前选中的归档项目会带徽标保留），切回未归档项目即可。空收件箱属正常情况，见 [首次使用](../usage/quick-start.md)。 |
| 终端返回 `TERMINAL_UNAVAILABLE` | 没有可用的节点接入：检查是否加了 `--disable-managed-nodes`（`v0.2.3` 起托管节点默认启用）或个人 `--runtime-config`；也要确认节点已登记并有可用端点。见 [多机与节点接入](../installation/node.md)，不要重复派发。 |
| `STORE_BUSY` 或 `storage_fault` | 先核对上次写入结果、磁盘空间、目录权限和并发占用。持续异常时停止写入并保留现场。 |
| `mode=recovery` | 恢复副本默认只读。按 [恢复演练](backup.md) 核对，不要直接改库解除只读。 |

求助时附上系统版本、CPU 架构、构建链接、失败步骤、HTTP 状态和脱敏错误信息。不要上传引导输出、Cookie、配对凭据、备份或终端全文。
