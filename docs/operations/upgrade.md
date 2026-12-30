# 升级与回退

[手册目录](../installation/README.md) · [备份与恢复](backup.md) · [安全配置](security.md) · [故障排查](troubleshooting.md)

以下按 [Ubuntu systemd 安装](../installation/server-linux.md) 举例，尚未完成实机升级演练。桌面程序和控制服务可以分别更新。若只换桌面端，退出应用后按 [桌面安装](../installation/desktop.md) 处理，保持服务运行。

## 先保留旧版本

1. 在服务运行时记录版本、构建提交、`data.schema_version` 和 `data.installation_id`。仅凭文件名不能判定兼容性。

```bash
/usr/local/bin/luwu version
curl -fsS http://127.0.0.1:7777/api/v1/health
```

2. 核对新版本说明及架构，按 Linux 安装页校验并解压。进入含新版 `luwu` 的目录。暂停新任务，核清现场。按 [停机备份步骤](backup.md) 停服务、备份并执行 `verify`，保留备份绝对路径。验证失败立即停止升级。
3. 确认 `systemctl is-active luwu.service` 显示 `inactive`。留存原程序，记下下面输出的目录路径。每条命令成功后才继续。

```bash
previous="/var/backups/luwu-bin-$(date +%Y%m%d-%H%M%S)"
sudo mkdir -m 0700 "$previous"
sudo install -m 0755 /usr/local/bin/luwu "$previous/luwu"
printf '原程序目录 %s\n' "$previous"
```

## 替换并验证

```bash
sudo install -m 0755 -o root -g root ./luwu /usr/local/bin/luwu
sudo systemctl start luwu.service
systemctl is-active luwu.service
curl -fsS http://127.0.0.1:7777/api/v1/health
curl -fsS -o /dev/null -w '%{http_code} %{content_type}\n' http://127.0.0.1:7777/
```

服务应为 `active`，状态为 `ok`，安装 ID 与原值一致，首页为 `200 text/html`。记录新的结构版本。普通重启与升级不会让已登录的会话失效（会话密钥在数据目录的 `session.key`），如已掉线则用本次启动打印的凭据或 `luwu bootstrap` 取的新凭据登录；抽查数据和配对，再恢复日常操作。

## 失败时如何回退

停止新服务，保留日志和升级后的目录。先判断新程序是否已经写入数据。启动中途失败也可能已执行迁移。

- 若新程序尚未接触数据库，或版本说明明确兼容且已确认数据可回退，可在同一终端恢复原程序。先确认 `previous` 指向本轮备份目录。

```bash
sudo install -m 0755 -o root -g root "${previous:?}/luwu" /usr/local/bin/luwu
sudo systemctl start luwu.service
```

- 若发生迁移、写入或无法确认兼容性，禁止让旧程序直接打开升级后的库。取回旧程序，使用升级前的备份在独立空目录进行 [只读恢复](backup.md)。记录备份之后的变更，核清可能丢失的数据，再决定是否切换。仅结构版本相同无法证明旧程序可安全写入。

任何异常均保留现场，勿删除锁文件或用空库替代原库。
