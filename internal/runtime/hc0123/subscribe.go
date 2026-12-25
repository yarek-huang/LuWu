package hc0123

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
)

// 心跳与过期门槛（个人版实施方案 §6.3）。
const (
	// HeartbeatInterval 是上游心跳周期。它只说明订阅仍有效，不是进程状态。
	HeartbeatInterval = 15 * time.Second
	// StaleAfter 是判定订阅过期的门槛。过期只是可达性判断，不是进程失败。
	StaleAfter = 45 * time.Second
)

// Subscription 是一条事件订阅，实现 runtime.Subscription。
//
// 上游事件在订阅通道上以 JSON 行到达（同样受 credit 约束）。seq 随 core 进程重启归零，
// 因此每个订阅 epoch 都要重新取快照，不能把 seq 当作跨重启的持久日志游标。
// 分包与粘包都要处理：一行可能跨多帧，一帧也可能包含多行。
type Subscription struct {
	client  *Client
	channel uint32

	mu       sync.Mutex
	epoch    uint64
	snapshot runtime.Snapshot
	view     *View
	queue    chan runtime.Delivery
	closed   bool
	// done 在订阅结束时关闭：Next 立刻返回，不必等满调用方的时限。
	done chan struct{}
	// failErr 记录订阅为什么结束（连接失效，或事件通道上的协议损坏）。
	failErr error
	// partial 是尚未成行的字节。它有上限：一个不发换行的对端不能让它无限增长。
	partial []byte
	// received 是已在此通道上收到的字节总数。
	received int
}

// SubscribeSnapshot 订阅事件并取初始快照。
func (c *Client) SubscribeSnapshot(ctx context.Context, req runtime.SubscribeRequest) (runtime.Subscription, error) {
	params := map[string]any{}
	if req.Terminal != nil {
		params["terminal"] = string(*req.Terminal)
	}
	if len(req.Labels) > 0 {
		params["labels"] = req.Labels
	}
	if req.ChildrenOf != nil {
		params["children_of"] = string(*req.ChildrenOf)
	}
	if len(req.Docs) > 0 {
		params["docs"] = req.Docs
	}

	raw, err := c.call(ctx, methodEventsSubscribe, params)
	if err != nil {
		return nil, err
	}
	var res subscribeResult
	if err := unmarshalResult(raw, &res); err != nil {
		return nil, err
	}

	records := make([]runtime.TerminalRecord, 0, len(res.Terminals))
	for _, t := range res.Terminals {
		rec, err := t.toRecord()
		if err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	sortRecords(records)

	snap := runtime.Snapshot{Seq: res.Seq, Terminals: records}
	sub := &Subscription{
		client:   c,
		queue:    make(chan runtime.Delivery, 256),
		done:     make(chan struct{}),
		snapshot: snap,
		view:     NewView(1, snap),
		epoch:    1,
	}
	if res.Channel != nil {
		sub.channel = *res.Channel
	} else {
		// plain 模式下连接本身承载通知。
		sub.channel = ChannelJSONRPC
	}

	c.subMu.Lock()
	c.sub = sub
	c.subMu.Unlock()

	return sub, nil
}

// Epoch 返回当前订阅 epoch。
func (s *Subscription) Epoch() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.epoch
}

// Snapshot 返回当前快照。
func (s *Subscription) Snapshot() runtime.Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshot
}

// View 返回事件应用后的当前视图。
func (s *Subscription) View() *View {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.view
}

// Channel 返回订阅通道号。
func (s *Subscription) Channel() uint32 { return s.channel }

// onBytes 接收订阅通道上的字节，切分成 JSON 行后逐条处理。
// 事件是小消息，因此收到即返还 credit，不占用额度。
//
// 尚未成行的字节有上限（与帧 payload 同一个数）：事件行是一行 JSON，
// 超过上限说明这一行不会成行，订阅按协议损坏结束，而不是把缓冲撑大。
func (s *Subscription) onBytes(data []byte) {
	s.mu.Lock()
	s.partial = append(s.partial, data...)
	s.received += len(data)
	var lines [][]byte
	for {
		i := bytes.IndexByte(s.partial, '\n')
		if i < 0 {
			break
		}
		line := bytes.TrimSpace(s.partial[:i])
		if len(line) > 0 {
			lines = append(lines, append([]byte(nil), line...))
		}
		s.partial = s.partial[i+1:]
	}
	overflow := len(s.partial) > maxLineBytes
	if overflow {
		s.partial = nil
		if s.failErr == nil {
			s.failErr = decodeErr("event line on channel %d exceeds %d bytes", s.channel, maxLineBytes)
		}
	}
	s.mu.Unlock()

	for _, line := range lines {
		s.onLine(line)
	}
	if overflow {
		// 先排空已经成行的事件，再结束订阅。
		s.end()
		return
	}
	if len(data) > 0 && s.channel != ChannelJSONRPC {
		_ = s.client.w.WriteCredit(s.channel, len(data))
	}
}

// onLine 处理一条通知：event、heartbeat 或 missed。
func (s *Subscription) onLine(line []byte) {
	var n Notification
	if err := json.Unmarshal(line, &n); err != nil {
		return
	}
	switch n.Method {
	case methodEvent:
		var p eventParams
		if err := json.Unmarshal(n.Params, &p); err != nil {
			return
		}
		ev, err := decodeEvent(p)
		if err != nil {
			return
		}
		s.mu.Lock()
		s.view.Apply(ev)
		s.mu.Unlock()
		s.push(runtime.Delivery{Kind: runtime.DeliveryEvent, Event: ev, Seq: ev.Seq, At: s.client.now()})

	case methodHeartbeat:
		var p heartbeatParams
		if err := json.Unmarshal(n.Params, &p); err != nil {
			return
		}
		s.push(runtime.Delivery{Kind: runtime.DeliveryHeartbeat, Seq: p.Seq, At: s.client.now()})

	case methodMissed:
		var p missedParams
		if err := json.Unmarshal(n.Params, &p); err != nil {
			return
		}
		records := make([]runtime.TerminalRecord, 0, len(p.Terminals))
		for _, t := range p.Terminals {
			rec, err := t.toRecord()
			if err != nil {
				continue
			}
			records = append(records, rec)
		}
		sortRecords(records)

		s.mu.Lock()
		// 落后补齐是一个新 epoch：快照替换当前视图，seq 不大于快照的事件全部丢弃，
		// 缺失的历史标为未知。
		s.epoch++
		snap := runtime.Snapshot{Epoch: s.epoch, Seq: p.Seq, Terminals: records}
		s.snapshot = snap
		s.view.Replace(s.epoch, snap)
		s.mu.Unlock()

		s.push(runtime.Delivery{
			Kind:     runtime.DeliveryMissed,
			Seq:      p.Seq,
			Snapshot: &snap,
			At:       s.client.now(),
		})
	}
}

func (s *Subscription) push(d runtime.Delivery) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return
	}
	select {
	case s.queue <- d:
	default:
		// 队列满说明调用方没有消费：不阻塞读取循环，也不丢弃连接。
	}
}

// Next 等待下一条投递。
//
// 订阅结束时立刻返回错误，不再干等到调用方自己的时限：调用方据此标 stale
// 并重连，但不得据此认为远端进程失败。
//
// 结束原因决定类别：连接没了或主动关闭是“不可达”；事件通道上出现了与固定协议
// 不符的数据是解码错误。两种情况都不说明远端进程已经结束。
func (s *Subscription) Next(ctx context.Context) (runtime.Delivery, error) {
	select {
	case d := <-s.queue:
		return d, nil
	case <-s.done:
		// 先排空已经投递的事件：结束不代表丢掉手上已经收到的东西。
		select {
		case d := <-s.queue:
			return d, nil
		default:
		}
		s.mu.Lock()
		cause := s.failErr
		s.mu.Unlock()
		kind := runtime.ErrUnreachable
		if k := runtime.KindOf(cause); k != "" {
			kind = k
		}
		return runtime.Delivery{}, &runtime.Error{Kind: kind, Message: "subscription closed", Cause: cause}
	case <-ctx.Done():
		return runtime.Delivery{}, &runtime.Error{Kind: runtime.ErrLuwuTimeout, Message: "subscription", Cause: ctx.Err()}
	}
}

// Close 结束订阅。
func (s *Subscription) Close() error {
	s.end()

	s.client.subMu.Lock()
	if s.client.sub == s {
		s.client.sub = nil
	}
	s.client.subMu.Unlock()
	return nil
}

// fail 在连接失效时结束订阅。调用方据此标 stale 并重连，
// 但不得据此认为远端进程失败。
func (s *Subscription) fail(err error) {
	s.mu.Lock()
	if s.failErr == nil {
		s.failErr = err
	}
	s.mu.Unlock()
	s.end()
}

// end 结束订阅并唤醒 Next。它幂等：主动 Close 与连接失效可以同时发生。
func (s *Subscription) end() {
	s.mu.Lock()
	closed := s.closed
	s.closed = true
	done := s.done
	s.mu.Unlock()
	if !closed && done != nil {
		close(done)
	}
}

// NewEpoch 在重连后建立新 epoch 的快照。core 重启会使 seq 归零，
// 因此必须重新订阅并全量核对，不能沿用旧 seq。
func (s *Subscription) NewEpoch(snap runtime.Snapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.epoch++
	snap.Epoch = s.epoch
	s.snapshot = snap
	s.view.Replace(s.epoch, snap)
}
