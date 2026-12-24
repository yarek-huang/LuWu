// Package hc0123 实现固定发行版 hc v0.1.23 的协议接入面。
//
// 依据是上游 v0.1.23 标签（提交 d21484342a1431b018f41e753b328ad049983649）的
// schema/README.md、schema/hc.openrpc.json 与 docs/security.md。本包只做协议编解码、
// 事件快照和连接适配，不含业务验收判断，也不读浏览器的任意 RPC。
//
// 首轮不包含同版本 master 新增的方法（machine.access、machine.block、network.*、
// stream.check/open）与 kind 7（SIZE_CONTROL）；收到这些输入时按未知处理并明确报错。
package hc0123
