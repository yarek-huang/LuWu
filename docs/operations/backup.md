# 备份、校验与只读恢复

[手册目录](../installation/README.md) · [升级](upgrade.md) · [排障](troubleshooting.md)

`backup` 保存 SQLite 快照、清单以及数据库所引用的材料和上下文对象。备份可能包含私有代码，请放在受限存储中，按需加密并保留异机副本。节点上的 Git 副本、工作树、终端现场、SSH 密钥和编码工具登录信息要单独管理。不要复制运行中的 `luwu.db` 或带安装身份的整个目录来创建第二套可写服务。

## 生成并检查备份

下列步骤采用停机备份。先记录健康接口中的安装 ID 和数据库结构版本，确认没有需保留的活动操作。选择与你安装方式相符的一组命令。每次换一个新目录，预留数据库数倍的磁盘空间和材料对象空间。任一步失败都应停下检查。

### Ubuntu systemd 安装

```bash
sudo systemctl stop luwu.service
sudo install -d -m 0700 -o luwu -g luwu /var/backups/luwu
snapshot="/var/backups/luwu/$(date +%Y%m%d-%H%M%S)"
sudo -u luwu /usr/local/bin/luwu backup --data-dir /var/lib/luwu --out "$snapshot"
sudo -u luwu /usr/local/bin/luwu verify --from "$snapshot"
printf '备份路径 %s\n' "$snapshot"
```

校验通过后记下完整路径。若本次仅做备份，执行 `sudo systemctl start luwu.service`：普通重启不会让已登录的会话失效（会话密钥在数据目录的 `session.key`）；需要重新登录时用启动窗口打印的引导凭据，或按需 `luwu bootstrap`。若接着升级，请保持停止状态。

### Linux 或 macOS 前台试用

先在启动窗口按 `Ctrl+C`，再到可执行文件所在目录操作。

```bash
umask 077
mkdir -p "$HOME/luwu-backups"
snapshot="$HOME/luwu-backups/$(date +%Y%m%d-%H%M%S)"
./luwu backup --data-dir "$HOME/luwu-data" --out "$snapshot"
./luwu verify --from "$snapshot"
```

Windows 使用 PowerShell 中的 ` .\luwu.exe` 和实际 Windows 数据路径。`verify` 失败时保留原库和错误信息，排查磁盘、文件缺失和权限。仅凭目录存在无法判定备份可用。

## 在隔离目录演练恢复

以下沿用上一步的 `snapshot` 变量。以创建备份的版本执行，目标必须是新目录，不要覆盖原库。Ubuntu systemd 安装使用下面的命令。

```bash
restored="/var/lib/luwu-check-$(date +%Y%m%d-%H%M%S)"
sudo install -d -m 0700 -o luwu -g luwu "$restored"
sudo -u luwu /usr/local/bin/luwu restore --from "$snapshot" --data-dir "$restored"
sudo -u luwu /usr/local/bin/luwu serve --data-dir "$restored" --listen 127.0.0.1:17778
```

前台试用目录对应的命令如下。

```bash
restored="$HOME/luwu-check-$(date +%Y%m%d-%H%M%S)"
./luwu restore --from "$snapshot" --data-dir "$restored"
./luwu serve --data-dir "$restored" --listen 127.0.0.1:17778
```

在另一个窗口执行 `curl -fsS http://127.0.0.1:17778/api/v1/health`。检查安装 ID 已变化、`mode` 为 `recovery`、`read_only` 为 `true`。用最近一次 `serve` 启动时输出的凭据和独立浏览器配置登录，抽查任务与交付记录。恢复会轮换会话密钥、撤销旧会话与旧凭据；恢复副本上读写混合的操作会被拒（只读观测如工作树检查仍允许）。演练完按 `Ctrl+C` 停止副本，保留原库与备份。

**恢复演练到只读核对为止。** 正式切换需要先确认原服务已停、没有残余执行、写入来源唯一，并由人确认激活。页面有激活舱（#64）：恢复副本顶栏亮出「只读恢复模式」徽标，点开可看实例诊断；勾选「我已核对恢复副本状态，确认退出恢复只读模式」并填写理由后点「激活为可写模式」即退出只读，理由随操作记入审计。请勿直接修改数据库或将凭据写入命令参数、历史或日志。实机恢复及恢复后重新派发仍待验证。
