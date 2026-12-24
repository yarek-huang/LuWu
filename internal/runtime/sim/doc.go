// Package sim 是固定发行版 hc v0.1.23 的模拟端，只在 L1 确定性测试中使用。
//
// 它按固定协议在内存连接上说话：plain 模式每行一条 JSON-RPC 消息，
// hello{framed:true} 之后切换为二进制帧。它用于复现“启动回执丢失”“记录丢失”
// “控制服务重启”“keep 产生新 shell”等风险，不能替代 L2–L4 的实机验证。
package sim
