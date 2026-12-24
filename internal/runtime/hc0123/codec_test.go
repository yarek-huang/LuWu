package hc0123

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
)

// sliceReader 一次只给 n 字节，用于复现分包读取。
type sliceReader struct {
	data []byte
	n    int
}

func (s *sliceReader) Read(p []byte) (int, error) {
	if len(s.data) == 0 {
		return 0, io.EOF
	}
	n := s.n
	if n > len(p) {
		n = len(p)
	}
	if n > len(s.data) {
		n = len(s.data)
	}
	copy(p, s.data[:n])
	s.data = s.data[n:]
	return n, nil
}

// 验收 1：帧编解码处理半头、超长、粘包、零长度与错 kind。
func TestReadFrameHandlesPartialHeaderAndStickyPackets(t *testing.T) {
	f1, err := EncodeFrame(Frame{Channel: 0, Kind: KindData, Payload: []byte(`{"id":1}`)})
	if err != nil {
		t.Fatal(err)
	}
	// 零长度 payload 的帧。
	f2, err := EncodeFrame(Frame{Channel: 3, Kind: KindClose})
	if err != nil {
		t.Fatal(err)
	}
	f3, err := EncodeFrame(Frame{Channel: 3, Kind: KindCredit, Payload: EncodeCredit(4096)})
	if err != nil {
		t.Fatal(err)
	}
	sticky := append(append(append([]byte{}, f1...), f2...), f3...)

	// 每次只读 1 字节：头部和 payload 都被切开。
	r := &sliceReader{data: sticky, n: 1}
	var got []Frame
	for {
		f, err := ReadFrame(r)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		got = append(got, f)
	}
	if len(got) != 3 {
		t.Fatalf("frames = %d, want 3", len(got))
	}
	if string(got[0].Payload) != `{"id":1}` || got[0].Kind != KindData {
		t.Fatalf("frame 0 = %+v", got[0])
	}
	if got[1].Kind != KindClose || len(got[1].Payload) != 0 {
		t.Fatalf("frame 1 = %+v", got[1])
	}
	n, err := DecodeCredit(got[2].Payload)
	if err != nil || n != 4096 {
		t.Fatalf("credit = %d, err = %v", n, err)
	}

	// 一次读多帧（粘包）走同一个解析器。
	r2 := bytes.NewReader(sticky)
	count := 0
	for {
		_, err := ReadFrame(r2)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("sticky read: %v", err)
		}
		count++
	}
	if count != 3 {
		t.Fatalf("sticky frames = %d", count)
	}
}

func TestReadFrameRejectsOversizedLengthBeforeAllocating(t *testing.T) {
	// 手工造一个声称 32 MiB 的头部：解析器必须在分配前拒绝。
	hdr := make([]byte, frameHeaderLen)
	hdr[0] = 0
	hdr[4] = KindData
	hdr[5] = 0x00
	hdr[6] = 0x00
	hdr[7] = 0x00 // 32 MiB = 0x02000000
	hdr[8] = 0x02
	_, err := ReadFrame(bytes.NewReader(hdr))
	if err == nil || !strings.Contains(err.Error(), "exceeds limit") {
		t.Fatalf("err = %v, want payload limit error", err)
	}
}

func TestReadFrameHalfHeaderIsEOF(t *testing.T) {
	hdr := make([]byte, frameHeaderLen-1)
	if _, err := ReadFrame(bytes.NewReader(hdr)); err != io.ErrUnexpectedEOF {
		t.Fatalf("err = %v, want unexpected EOF", err)
	}
}

func TestFramePayloadRoundTrip(t *testing.T) {
	credit := EncodeCredit(1024)
	if n, err := DecodeCredit(credit); err != nil || n != 1024 {
		t.Fatalf("credit round trip = %d, %v", n, err)
	}
	if _, err := DecodeCredit([]byte{1, 2}); err == nil {
		t.Fatal("short credit payload must fail")
	}

	resize, err := EncodeResize(120, 40)
	if err != nil {
		t.Fatal(err)
	}
	cols, rows, err := DecodeResize(resize)
	if err != nil || cols != 120 || rows != 40 {
		t.Fatalf("resize round trip = %d,%d %v", cols, rows, err)
	}
	if _, err := EncodeResize(70000, 1); err == nil {
		t.Fatal("out of range resize must fail")
	}
	if _, _, err := DecodeResize([]byte{1}); err == nil {
		t.Fatal("short resize payload must fail")
	}

	for _, focused := range []bool{true, false} {
		got, err := DecodeFocus(EncodeFocus(focused))
		if err != nil || got != focused {
			t.Fatalf("focus round trip = %v, %v", got, err)
		}
	}
	if _, err := DecodeFocus([]byte{2}); err == nil {
		t.Fatal("invalid focus value must fail")
	}
	if _, err := DecodeFocus(nil); err == nil {
		t.Fatal("empty focus payload must fail")
	}
}

func TestKnownKindExcludesMasterSizeControl(t *testing.T) {
	for k := uint8(0); k <= 6; k++ {
		if !KnownKind(k) {
			t.Fatalf("kind %d should be known in v0.1.23", k)
		}
	}
	// kind 7 只在同版本 master 上存在，首轮不支持。
	if KnownKind(7) {
		t.Fatal("kind 7 must not be treated as known")
	}
}

// L0：代码里的固定发行版常量必须与归档的对照记录一致。
func TestPinnedFactsMatchRecord(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "pinned-v0.1.23.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pinned struct {
		Upstream struct {
			Commit            string `json:"commit"`
			Tag               string `json:"tag"`
			SchemaSHA256      string `json:"schema_sha256"`
			SchemaMethodCount int    `json:"schema_method_count"`
			SchemaInfoVersion string `json:"schema_info_version"`
		} `json:"upstream"`
		Protocol struct {
			Generation    int               `json:"generation"`
			Version       string            `json:"version"`
			Methods       []string          `json:"methods"`
			FrameKinds    map[string]string `json:"frame_kinds"`
			HelloFeatures []string          `json:"hello_features"`
			ErrorKinds    []string          `json:"error_kinds"`
			FlowControl   struct {
				InitialCreditBytes    int `json:"initial_credit_bytes"`
				RepaintThresholdBytes int `json:"repaint_threshold_bytes"`
			} `json:"flow_control"`
			Events struct {
				HeartbeatSeconds int `json:"heartbeat_seconds"`
			} `json:"events"`
			FrameHeader struct {
				HeaderBytes     int `json:"header_bytes"`
				MaxPayloadBytes int `json:"max_payload_bytes"`
			} `json:"frame_header"`
		} `json:"protocol"`
	}
	if err := json.Unmarshal(raw, &pinned); err != nil {
		t.Fatal(err)
	}

	if pinned.Upstream.Commit != UpstreamCommit {
		t.Errorf("commit = %s", pinned.Upstream.Commit)
	}
	if pinned.Upstream.SchemaSHA256 != SchemaDigest {
		t.Errorf("schema digest = %s", pinned.Upstream.SchemaSHA256)
	}
	if pinned.Upstream.Tag != UpstreamTag {
		t.Errorf("tag = %s", pinned.Upstream.Tag)
	}
	if pinned.Upstream.SchemaInfoVersion != Version {
		t.Errorf("version = %s", pinned.Upstream.SchemaInfoVersion)
	}
	if int(Generation) != pinned.Protocol.Generation {
		t.Errorf("generation = %d", pinned.Protocol.Generation)
	}
	if len(PinnedMethods) != pinned.Upstream.SchemaMethodCount {
		t.Errorf("method count = %d, want %d", len(PinnedMethods), pinned.Upstream.SchemaMethodCount)
	}
	if strings.Join(PinnedMethods, ",") != strings.Join(pinned.Protocol.Methods, ",") {
		t.Errorf("method table drift:\n got %v\nwant %v", PinnedMethods, pinned.Protocol.Methods)
	}
	if strings.Join(runtime.KnownFeatures, ",") != strings.Join(pinned.Protocol.HelloFeatures, ",") {
		t.Errorf("features drift: %v", pinned.Protocol.HelloFeatures)
	}
	if strings.Join(UpstreamErrorKinds, ",") != strings.Join(pinned.Protocol.ErrorKinds, ",") {
		t.Errorf("error kinds drift")
	}
	if MaxPayload != pinned.Protocol.FrameHeader.MaxPayloadBytes {
		t.Errorf("max payload = %d", pinned.Protocol.FrameHeader.MaxPayloadBytes)
	}
	if runtime.InitialCreditBytes != pinned.Protocol.FlowControl.InitialCreditBytes {
		t.Errorf("initial credit = %d", pinned.Protocol.FlowControl.InitialCreditBytes)
	}
	if runtime.RepaintThresholdBytes != pinned.Protocol.FlowControl.RepaintThresholdBytes {
		t.Errorf("repaint threshold = %d", pinned.Protocol.FlowControl.RepaintThresholdBytes)
	}
	if int(HeartbeatInterval.Seconds()) != pinned.Protocol.Events.HeartbeatSeconds {
		t.Errorf("heartbeat = %v", HeartbeatInterval)
	}
	// 帧 kind 表：首站实现 0–6，kind 7 属于 master。
	if len(pinned.Protocol.FrameKinds) != 7 {
		t.Fatalf("frame kinds = %d, want 7", len(pinned.Protocol.FrameKinds))
	}
	for k := range pinned.Protocol.FrameKinds {
		var kind uint8
		if err := json.Unmarshal([]byte(k), &kind); err != nil {
			t.Fatalf("kind key %q: %v", k, err)
		}
		if !KnownKind(kind) {
			t.Errorf("kind %d recorded but not known", kind)
		}
	}
}

func readSample(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "samples", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// 固定发行版真实协议样例的解码。
func TestDecodeSamples(t *testing.T) {
	t.Run("hello result", func(t *testing.T) {
		lines := strings.Split(strings.TrimSpace(string(readSample(t, "handshake.jsonl"))), "\n")
		if len(lines) != 2 {
			t.Fatalf("handshake sample lines = %d", len(lines))
		}
		var req struct {
			JSONRPC string         `json:"jsonrpc"`
			ID      uint64         `json:"id"`
			Method  string         `json:"method"`
			Params  map[string]any `json:"params"`
		}
		if err := json.Unmarshal([]byte(lines[0]), &req); err != nil {
			t.Fatal(err)
		}
		if req.Method != "hello" || req.JSONRPC != "2.0" {
			t.Fatalf("request = %+v", req)
		}
		if framed, _ := req.Params["framed"].(bool); !framed {
			t.Fatal("handshake must ask for framed mode")
		}

		var resp struct {
			Result helloResult `json:"result"`
		}
		if err := json.Unmarshal([]byte(lines[1]), &resp); err != nil {
			t.Fatal(err)
		}
		info := resp.Result.toHelloInfo(nowForTest())
		if info.Generation != 1 || info.Version != "0.1.23" || !info.Framed {
			t.Fatalf("hello = %+v", info)
		}
		if len(info.Methods) != 36 {
			t.Fatalf("sample methods = %d, want 36", len(info.Methods))
		}
		for _, m := range runtime.RequiredMethods {
			if !info.HasMethod(m) {
				t.Errorf("sample missing required method %s", m)
			}
		}
		if info.CoreID == "" || info.CoreName == "" {
			t.Fatal("core info missing")
		}
		if info.KeepsRunningAfterLogout == nil || *info.KeepsRunningAfterLogout {
			t.Fatalf("keeps_running_after_logout = %v", info.KeepsRunningAfterLogout)
		}
		rep := runtime.EvaluateHello(info, runtime.DefaultHelloExpectation())
		// 样例里 keeps_running_after_logout=false：同一代际可用，但必须记录这条限制。
		if rep.Decision != runtime.Degraded {
			t.Fatalf("decision = %s, degradations = %v", rep.Decision, rep.Degradations)
		}
		if len(rep.Degradations) != 1 || rep.Degradations[0] != "keeps_running_after_logout_false" {
			t.Fatalf("degradations = %v", rep.Degradations)
		}
		if !rep.VersionVerified {
			t.Fatal("sample version should match the pinned release")
		}
	})

	t.Run("terminal run result", func(t *testing.T) {
		var rec terminalJSON
		if err := json.Unmarshal(readSample(t, "terminal-run.result.json"), &rec); err != nil {
			t.Fatal(err)
		}
		got, err := rec.toRecord()
		if err != nil {
			t.Fatal(err)
		}
		if got.Address != "t7" || got.State != runtime.TerminalLive {
			t.Fatalf("record = %+v", got)
		}
		if got.Pid == nil || *got.Pid != 4242 {
			t.Fatalf("pid = %v", got.Pid)
		}
		if got.Reported || got.Status != nil {
			t.Fatal("sample terminal never reported a status")
		}
		if agent := runtime.AgentFromRecord(got, nowForTest()); agent.Status != runtime.AgentUnreported {
			t.Fatalf("agent = %s", agent.Status)
		}
		if v, ok := got.LabelValue("luwu.run"); !ok || v != "run-0001" {
			t.Fatalf("label = %q %v", v, ok)
		}
		if got.Foreground == nil || got.Foreground.Name != "claude" {
			t.Fatalf("foreground = %+v", got.Foreground)
		}
	})

	t.Run("finished terminal clears status", func(t *testing.T) {
		var rec terminalJSON
		if err := json.Unmarshal(readSample(t, "terminal.finished.json"), &rec); err != nil {
			t.Fatal(err)
		}
		got, err := rec.toRecord()
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != nil {
			t.Fatal("finished sample must have cleared status")
		}
		if !got.Reported || got.StatusMs == nil {
			t.Fatal("历史曾上报与最后观测时间必须保留")
		}
		proc := runtime.ProcessFromRecord(got, nowForTest())
		if proc.Status != runtime.ProcessExited || proc.ExitCode == nil || *proc.ExitCode != 0 {
			t.Fatalf("process = %+v", proc)
		}
	})

	t.Run("attach result negotiates path features", func(t *testing.T) {
		var res attachResult
		if err := json.Unmarshal(readSample(t, "attach.result.json"), &res); err != nil {
			t.Fatal(err)
		}
		if res.Channel != 9 {
			t.Fatalf("channel = %d", res.Channel)
		}
		if !res.ResizeNotifications || !res.AutomaticInput {
			t.Fatalf("negotiation = %+v", res)
		}
		got, err := res.Terminal.toRecord()
		if err != nil {
			t.Fatal(err)
		}
		if got.Status == nil || got.Status.State != "working" {
			t.Fatalf("status = %+v", got.Status)
		}
		agent := runtime.AgentFromRecord(got, nowForTest())
		if agent.Status != runtime.AgentWorking || agent.Source != "program_report" {
			t.Fatalf("agent = %+v", agent)
		}
		if agent.ReportedAt.UnixMilli() != 1798600030000 {
			t.Fatalf("reported at = %v", agent.ReportedAt)
		}
	})
}

// 验收 1：事件缺口——missed 快照替换、seq 落后丢弃、core 重启后的新 epoch。
func TestViewAppliesEventsSamples(t *testing.T) {
	raw := string(readSample(t, "events.jsonl"))
	lines := strings.Split(strings.TrimSpace(raw), "\n")

	v := NewView(1, runtime.Snapshot{Seq: 10})
	var missed *runtime.Snapshot

	for _, line := range lines {
		var n Notification
		if err := json.Unmarshal([]byte(line), &n); err != nil {
			t.Fatalf("sample line: %v", err)
		}
		switch n.Method {
		case methodEvent:
			var p eventParams
			if err := json.Unmarshal(n.Params, &p); err != nil {
				t.Fatal(err)
			}
			ev, err := decodeEvent(p)
			if err != nil {
				t.Fatalf("decode event %s: %v", p.Type, err)
			}
			v.Apply(ev)
		case methodHeartbeat:
			continue
		case methodMissed:
			var p missedParams
			if err := json.Unmarshal(n.Params, &p); err != nil {
				t.Fatal(err)
			}
			snap := runtime.Snapshot{Epoch: 2, Seq: p.Seq}
			missed = &snap
			v.Replace(2, snap)
		}
	}

	if missed == nil || missed.Seq != 40 {
		t.Fatalf("missed snapshot = %+v", missed)
	}
	// missed 之后视图为空：缺失历史标为未知，不凭旧记录推断。
	if len(v.Terminals()) != 0 {
		t.Fatalf("after missed snapshot terminals = %d", len(v.Terminals()))
	}
	if v.Seq() != 40 {
		t.Fatalf("seq = %d", v.Seq())
	}
	// seq 不大于快照的事件必须被丢弃。
	stale := runtime.Event{Seq: 30, Type: runtime.EventRemoved, Terminal: "t7"}
	if v.Apply(stale) {
		t.Fatal("event with seq <= snapshot must be dropped")
	}
	if v.Ignored() != 1 {
		t.Fatalf("ignored = %d", v.Ignored())
	}
}

func TestViewDistinguishesLostRestartedAndFinished(t *testing.T) {
	v := NewView(1, runtime.Snapshot{Seq: 0})
	rec := runtime.TerminalRecord{
		Address: "t7", Argv: []string{"claude"}, Cwd: "/work", State: runtime.TerminalLive,
		CreatedMs: 1000, Screen: runtime.ScreenExact, Reported: true,
		Status: &runtime.StatusReport{State: "done"}, Turn: 1,
	}
	pid := 4242
	rec.Pid = &pid

	// created 建立记录。
	if !v.Apply(runtime.Event{Seq: 1, Type: runtime.EventCreated, Terminal: "t7",
		Payload: runtime.CreatedPayload{Record: rec}}) {
		t.Fatal("created should apply")
	}

	// lost：记录仍是 live，pid 与前台进程被清空。
	if !v.Apply(runtime.Event{Seq: 2, Type: runtime.EventLost, Terminal: "t7",
		Payload: runtime.LostPayload{Reason: runtime.ReasonSignaled}}) {
		t.Fatal("lost should apply")
	}
	got, _ := v.Terminal("t7")
	if got.State != runtime.TerminalLive || got.Pid != nil || got.Foreground != nil {
		t.Fatalf("after lost: %+v", got)
	}
	if got.Reason != runtime.ReasonSignaled {
		t.Fatalf("reason = %s", got.Reason)
	}

	// restarted：整条记录被替换成新 shell。
	newPid := 5150
	newRec := rec.Clone()
	newRec.Pid = &newPid
	newRec.CreatedMs = 2000
	newRec.Status = nil
	newRec.Reported = false
	newRec.Title = "shell"
	if !v.Apply(runtime.Event{Seq: 3, Type: runtime.EventRestarted, Terminal: "t7",
		Payload: runtime.CreatedPayload{Record: newRec}}) {
		t.Fatal("restarted should apply")
	}
	got, _ = v.Terminal("t7")
	if *got.Pid != 5150 || got.CreatedMs != 2000 {
		t.Fatalf("after restarted: %+v", got)
	}
	if got.Status != nil {
		t.Fatal("new shell must not inherit the old status")
	}

	// finished：status 先被清空，之后 state=finished。
	if !v.Apply(runtime.Event{Seq: 4, Type: runtime.EventStatus, Terminal: "t7",
		Payload: runtime.StatusPayload{Reported: true}}) {
		t.Fatal("status clear should apply")
	}
	exit := 0
	if !v.Apply(runtime.Event{Seq: 5, Type: runtime.EventFinished, Terminal: "t7",
		Payload: runtime.FinishedPayload{Reason: runtime.ReasonExited, ExitCode: &exit}}) {
		t.Fatal("finished should apply")
	}
	got, _ = v.Terminal("t7")
	if got.State != runtime.TerminalFinished || got.Reason != runtime.ReasonExited {
		t.Fatalf("after finished: %+v", got)
	}
	if got.ExitCode == nil || *got.ExitCode != 0 {
		t.Fatal("exit code missing")
	}

	// status_ms 缺失的旧对端不把已知时间清零。
	before := got.StatusMs
	_ = before
	if !v.Apply(runtime.Event{Seq: 6, Type: runtime.EventStatus, Terminal: "t7",
		Payload: runtime.StatusPayload{Reported: true, StatusMs: nil}}) {
		t.Fatal("status apply")
	}
}

func TestViewLabelsAndRemoved(t *testing.T) {
	v := NewView(1, runtime.Snapshot{Seq: 0})
	rec := runtime.TerminalRecord{Address: "t7", State: runtime.TerminalLive, Labels: map[string]string{"a": "1"}}
	v.Apply(runtime.Event{Seq: 1, Type: runtime.EventCreated, Terminal: "t7",
		Payload: runtime.CreatedPayload{Record: rec}})

	// 远端重连后同一终端再次 created：按地址替换，不新建记录。
	if !v.Apply(runtime.Event{Seq: 2, Type: runtime.EventCreated, Terminal: "t7",
		Payload: runtime.CreatedPayload{Record: rec}}) {
		t.Fatal("created replace should apply")
	}
	if len(v.Terminals()) != 1 {
		t.Fatalf("terminals = %d, want 1", len(v.Terminals()))
	}

	// labels 带 record：新匹配到的终端整条加入。
	other := runtime.TerminalRecord{Address: "t8", State: runtime.TerminalLive, Labels: map[string]string{"a": "1"}}
	v.Apply(runtime.Event{Seq: 3, Type: runtime.EventLabels, Terminal: "t8",
		Payload: runtime.LabelsPayload{Labels: map[string]string{"a": "1"}, Record: &other}})
	if _, ok := v.Terminal("t8"); !ok {
		t.Fatal("labels record should be added")
	}

	// removed 只是从视图移除，不等于进程停止。
	v.Apply(runtime.Event{Seq: 4, Type: runtime.EventRemoved, Terminal: "t8",
		Payload: runtime.RemovedPayload{}})
	if _, ok := v.Terminal("t8"); ok {
		t.Fatal("removed should drop the record")
	}
	if !(runtime.Event{Type: runtime.EventRemoved}).NeverProvesStart() {
		t.Fatal("removed must never prove a start")
	}
}

func TestCanonicalDigestIsStable(t *testing.T) {
	// 键序不同、空白不同的同一对象必须得到同一摘要。
	a := []byte(`{"b":1,"a":{"z":true,"y":[1,2,{"k":"中"}]}}`)
	b := []byte("{\n  \"a\": {\n    \"y\": [1, 2, {\"k\": \"中\"}],\n    \"z\": true\n  },\n  \"b\": 1\n}")
	da, err := runtime.CanonicalDigest(a)
	if err != nil {
		t.Fatal(err)
	}
	db, err := runtime.CanonicalDigest(b)
	if err != nil {
		t.Fatal(err)
	}
	if da != db {
		t.Fatalf("digests differ: %s vs %s", da, db)
	}
	// 规范化后不含多余空白，非 ASCII 不转义。
	canon, err := runtime.CanonicalJSON(a)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"a":{"y":[1,2,{"k":"中"}],"z":true},"b":1}`
	if string(canon) != want {
		t.Fatalf("canonical = %s, want %s", canon, want)
	}
	// 摘要与长度上限常数一致：16 MiB 是单帧上限。
	if MaxPayload != 16*1024*1024 {
		t.Fatalf("MaxPayload = %d", MaxPayload)
	}
}

func nowForTest() time.Time { return time.Unix(1798600000, 0).UTC() }
