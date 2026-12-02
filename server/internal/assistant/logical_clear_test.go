package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type clearTestDevices struct {
	*fleetDevs
	announced bool
}

func (d clearTestDevices) NodeAnnounced(machine, capability string) bool {
	return d.announced && machine == "server" && capability == nodeproto.AssistantSegmentClear
}

func clearTestFixture(t *testing.T, status string, announced bool) (*Service, *db.DB, clearTestDevices) {
	t.Helper()
	s, _, d, oldHistory := historyFixture(t)
	devices := clearTestDevices{fleetDevs: newFleetDevs(), announced: announced}
	node := devices.add("server", "Fixture")
	devices.setSessions("server", []proto.Session{
		{SessionID: "lead-chat", Assistant: true, Cwd: "/home/u/.persona/assistant", Agent: "codex", Launcher: "codex", Model: "test-model", PermissionMode: "default", Status: status},
		{SessionID: "side-chat", Assistant: true, Cwd: "/home/u/.persona/assistant", Agent: "codex", Launcher: "codex", Status: proto.StatusIdle},
		{SessionID: "empty-chat", Assistant: true, Cwd: "/home/u/.persona/assistant", Agent: "codex", Launcher: "codex", Model: "test-model", Status: proto.StatusIdle},
	})
	s.devs = &logicalDevices{Devices: devices, s: s}
	node.call = func(method string, raw json.RawMessage) (any, error) {
		var p struct {
			Session string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		switch method {
		case DeviceSessionItems:
			if p.Session == "empty-chat" {
				return historyPage{History: "empty", Items: []proto.Item{}}, nil
			}
			return oldHistory.page("server", raw)
		case "session.item":
			return oldHistory.items[0], nil
		case "assistant.segment.turn":
			state := map[string]any{"status": status}
			if status == proto.StatusWorking {
				state["turn_id"], state["expires_at"] = "running-turn", time.Now().Add(time.Minute)
			}
			return state, nil
		case "assistant.segment.interrupt":
			return map[string]any{"settled": true, "status": proto.StatusIdle}, nil
		case "assistant.segment.check":
			return segmentTarget{Registered: true, Engine: "codex", SupervisionPolicy: true, Prepare: true}, nil
		case "assistant.segment.prepare":
			return map[string]any{"session_id": "empty-chat", "prepared": true}, nil
		case "assistant.prepare":
			return map[string]string{"cwd": "/example/assistant"}, nil
		default:
			return map[string]bool{"ok": true}, nil
		}
	}
	return s, d, devices
}

func clearTestPost(t *testing.T, s *Service, id, token string) (int, map[string]any) {
	t.Helper()
	p, err := json.Marshal(map[string]any{"machine_id": "server", "operation_id": "my-clear", "expected_epoch": 1, "confirmation_token": token})
	if err != nil {
		t.Fatal(err)
	}
	status, raw := conversationSwitchTestCall(t, s, http.MethodPost, "/api/v1/assistant/conversations/"+id+"/clear", "", string(p))
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return status, out
}

func TestDirectionClearHTTP(t *testing.T) {
	t.Run("idle preserves the public identity", func(t *testing.T) {
		s, d, devices := clearTestFixture(t, proto.StatusIdle, true)
		status, out := clearTestPost(t, s, "lead-chat", "")
		if status != http.StatusOK || out["phase"] != "accepted" {
			t.Fatalf("idle clear HTTP %d: %v", status, out)
		}
		c, err := d.LogicalConversation(t.Context(), "server", "lead-chat")
		if err != nil || c == nil {
			t.Fatalf("logical conversation: %+v %v", c, err)
		}
		a, ok := c.Active()
		if !ok || c.Epoch != 2 || c.SessionID != "lead-chat" || a.SessionID != "empty-chat" || !s.isLeader(t.Context(), c.SessionID) {
			t.Fatalf("clear lost the direction or its new segment: %+v", c)
		}
		status, out = clearTestPost(t, s, "lead-chat", "")
		if status != http.StatusOK || out["phase"] != "accepted" || len(devices.callsTo("server", "assistant.segment.prepare")) != 1 {
			t.Fatalf("replayed clear HTTP %d: %v", status, out)
		}
	})
	t.Run("busy requires confirmation for the reported turn", func(t *testing.T) {
		s, _, devices := clearTestFixture(t, proto.StatusWorking, true)
		status, out := clearTestPost(t, s, "lead-chat", "")
		state, _ := out["state"].(map[string]any)
		token, _ := out["confirmation_token"].(string)
		if status != http.StatusConflict || out["code"] != "segment_confirmation_required" || state["turn_id"] != "running-turn" || token == "" {
			t.Fatalf("preflight HTTP %d: %v", status, out)
		}
		if calls := devices.callsTo("server", "assistant.segment.interrupt"); len(calls) != 0 {
			t.Fatalf("preflight interrupted a turn: %s", calls)
		}
		status, out = clearTestPost(t, s, "lead-chat", token)
		calls := devices.callsTo("server", "assistant.segment.interrupt")
		if status != http.StatusOK || out["phase"] != "accepted" || len(calls) != 1 || !strings.Contains(string(calls[0]), `"expected_turn_id":"running-turn"`) {
			t.Fatalf("confirmed clear HTTP %d %v; interrupt calls %s", status, out, calls)
		}
		if calls := devices.callsTo("server", "session.interrupt"); len(calls) != 0 {
			t.Fatalf("clear used ordinary stop: %s", calls)
		}
	})
	t.Run("old node rejects the direction and ordinary chats are ineligible", func(t *testing.T) {
		s, _, devices := clearTestFixture(t, proto.StatusIdle, false)
		status, out := clearTestPost(t, s, "lead-chat", "")
		if status != http.StatusConflict || out["code"] != "segment_clear_unsupported" {
			t.Fatalf("old-node HTTP %d: %v", status, out)
		}
		status, out = clearTestPost(t, s, "side-chat", "")
		if status != http.StatusConflict || out["code"] != "segment_clear_ineligible" {
			t.Fatalf("ordinary conversation HTTP %d: %v", status, out)
		}
		if calls := devices.callsTo("server", "assistant.segment.turn"); len(calls) != 0 {
			t.Fatalf("ineligible requests reached the Node: %s", calls)
		}
	})
}

func clearTestWrapNode(devices clearTestDevices, wrap func(func(string, json.RawMessage) (any, error), string, json.RawMessage) (any, error)) {
	devices.mu.Lock()
	defer devices.mu.Unlock()
	node := devices.machines["server"]
	previous := node.call
	node.call = func(method string, raw json.RawMessage) (any, error) { return wrap(previous, method, raw) }
}

func TestDirectionClearRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		state      map[string]any
		refuse     bool
	}{
		{name: "changed turn", code: "segment_turn_changed", state: map[string]any{"status": "working", "turn_id": "next-turn"}},
		{name: "blocked interaction", code: "segment_interaction_pending", state: map[string]any{"status": "blocked"}},
		{name: "unpreservable background work", code: "segment_background_work", refuse: true},
		{name: "unconfirmed interrupt", code: "segment_interrupt_unconfirmed", refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, devices := clearTestFixture(t, proto.StatusWorking, true)
			_, preflight := clearTestPost(t, s, "lead-chat", "")
			token, _ := preflight["confirmation_token"].(string)
			if token == "" {
				t.Fatalf("no confirmation: %v", preflight)
			}
			clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
				if method == "assistant.segment.interrupt" && tc.refuse {
					return nil, &rpc.Error{Code: tc.code, Data: json.RawMessage(`{"status":"working","turn_id":"running-turn"}`)}
				}
				if method == "assistant.segment.turn" && tc.state != nil {
					return tc.state, nil
				}
				return previous(method, raw)
			})
			status, out := clearTestPost(t, s, "lead-chat", token)
			if status != http.StatusConflict || out["code"] != tc.code || out["state"] == nil || len(devices.callsTo("server", "assistant.segment.prepare")) != 0 {
				t.Fatalf("clear refused %d: %v", status, out)
			}
			if !tc.refuse && len(devices.callsTo("server", "assistant.segment.interrupt")) != 0 {
				t.Fatal("manager interrupted a blocked or changed turn")
			}
		})
	}
	t.Run("expired confirmation", func(t *testing.T) {
		s, _, devices := clearTestFixture(t, proto.StatusWorking, true)
		status, out := clearTestPost(t, s, "lead-chat", "invalid-or-expired")
		if status != http.StatusConflict || out["code"] != "segment_confirmation_expired" || out["state"] == nil || len(devices.callsTo("server", "assistant.segment.interrupt")) != 0 {
			t.Fatalf("expired confirmation HTTP %d: %v", status, out)
		}
	})
}

func TestDirectionClearFreezesDeliveriesAndFollowups(t *testing.T) {
	ctx := t.Context()
	s, d, devices := clearTestFixture(t, proto.StatusIdle, true)
	now := time.Now().UTC()
	const followup = "due-followup"
	sc, err := s.lockedSchedule(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = s.saveLocked(sc, []Task{{ID: followup, MachineID: "server", SessionID: "lead-chat", Title: "Check pending work", Prompt: "Continue the follow-up", Repeat: repeatOnce, Enabled: true, At: now}})
	sc.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var preparing atomic.Bool
	clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
		if method == "assistant.segment.prepare" && !preparing.Swap(true) {
			return nil, rpc.ErrClosed
		}
		if method == "assistant.segment.receipt" && !preparing.Load() {
			return map[string]any{"session_id": "empty-chat", "prepared": true}, nil
		}
		return previous(method, raw)
	})
	status, out := clearTestPost(t, s, "lead-chat", "")
	if status != http.StatusAccepted || out["phase"] != "in_doubt" {
		t.Fatalf("clear receipt was lost: HTTP %d %v", status, out)
	}
	p := map[string]any{"session_id": "lead-chat", "text": "message while clearing", "client_msg_id": "held-message"}
	var queued logicalQueuedReply
	if err := s.call(ctx, "server", DeviceAssistantSend, p, &queued); err != nil || !queued.Queued {
		t.Fatalf("input was not held: %+v %v", queued, err)
	}
	s.runDue(ctx, now.Add(time.Second))
	sc.inflight.Wait()
	sc, err = s.lockedSchedule(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := sc.indexLocked(followup)
	stillDue := i >= 0 && sc.tasks[i].Enabled && sc.tasks[i].LastRun.IsZero()
	sc.mu.Unlock()
	if !stillDue || len(devices.callsTo("server", DeviceAssistantSend)) != 0 {
		t.Fatalf("follow-up was consumed or something sent before activation: due=%v sends=%s", stillDue, devices.callsTo("server", DeviceAssistantSend))
	}
	preparing.Store(false)
	status, out = clearTestPost(t, s, "lead-chat", "")
	if status != http.StatusOK || out["phase"] != "accepted" {
		t.Fatalf("recovered clear HTTP %d %v", status, out)
	}
	c, err := d.LogicalConversation(ctx, "server", "lead-chat")
	if err != nil || c == nil || c.Epoch != 2 {
		t.Fatalf("recovered root: %+v %v", c, err)
	}
	calls := devices.callsTo("server", DeviceAssistantSend)
	if len(calls) != 1 || !strings.Contains(string(calls[0]), `"session_id":"empty-chat"`) || !strings.Contains(string(calls[0]), `"text":"message while clearing"`) {
		t.Fatalf("held message did not reach the empty segment exactly once: %s", calls)
	}
	s.runDue(ctx, now.Add(2*time.Second))
	sc.inflight.Wait()
	calls = devices.callsTo("server", DeviceAssistantSend)
	if len(calls) != 2 || !strings.Contains(string(calls[1]), `"session_id":"empty-chat"`) || !strings.Contains(string(calls[1]), "Continue the follow-up") {
		t.Fatalf("follow-up did not reach the new physical segment: %s", calls)
	}
}

func TestDirectionClearFeedBoundary(t *testing.T) {
	s, _, _ := clearTestFixture(t, proto.StatusIdle, true)
	put := func(id string) {
		t.Helper()
		if added, err := s.appendFeedOnce(context.Background(), id, "lead-chat", feedNotice, "", noticeBody{Text: id}); err != nil || !added {
			t.Fatalf("seed feed %s: %v", id, err)
		}
	}
	put("before-clear")
	if status, out := clearTestPost(t, s, "lead-chat", ""); status != http.StatusOK {
		t.Fatalf("clear HTTP %d: %v", status, out)
	}
	put("after-clear")
	for _, tc := range []struct{ query, want, absent string }{
		{"", "after-clear", "before-clear"},
		{"?paginate=1", "after-clear", "before-clear"},
		{"?paginate=1&before_clear=1", "before-clear", "after-clear"},
	} {
		status, body := conversationSwitchTestCall(t, s, http.MethodGet, "/api/v1/assistant/conversations/lead-chat/feed"+tc.query, "", "")
		if status != http.StatusOK || !strings.Contains(string(body), tc.want) || strings.Contains(string(body), tc.absent) {
			t.Errorf("feed %s HTTP %d: %s", tc.query, status, body)
		}
	}
}

func TestDirectionClearConcurrentRetry(t *testing.T) {
	s, d, devices := clearTestFixture(t, proto.StatusIdle, true)
	started, unblock := make(chan struct{}), make(chan struct{})
	var release sync.Once
	defer release.Do(func() { close(unblock) })
	clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
		if method == "assistant.segment.prepare" {
			close(started)
			<-unblock
		}
		return previous(method, raw)
	})
	type reply struct {
		status int
		body   map[string]any
	}
	done := make(chan reply, 1)
	go func() {
		status, out := clearTestPost(t, s, "lead-chat", "")
		done <- reply{status, out}
	}()
	select {
	case <-started:
	case out := <-done:
		t.Fatalf("prepare did not start: %+v", out)
	case <-time.After(5 * time.Second):
		t.Fatal("prepare did not start")
	}
	if status, out := clearTestPost(t, s, "lead-chat", ""); status != http.StatusAccepted || out["phase"] != "preparing" {
		t.Fatalf("concurrent replay HTTP %d: %v", status, out)
	}
	status, body := conversationSwitchTestCall(t, s, http.MethodPost, "/api/v1/assistant/conversations/lead-chat/clear", "", `{"machine_id":"server","operation_id":"competing-clear","expected_epoch":1}`)
	if status != http.StatusConflict || !strings.Contains(string(body), `"code":"busy"`) {
		t.Fatalf("competing operation HTTP %d: %s", status, body)
	}
	release.Do(func() { close(unblock) })
	select {
	case out := <-done:
		if out.status != http.StatusOK || out.body["phase"] != "accepted" {
			t.Fatalf("first request HTTP %d: %v", out.status, out.body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("activation did not complete")
	}
	c, err := d.LogicalConversation(t.Context(), "server", "lead-chat")
	if err != nil || c == nil || c.Epoch != 2 || c.ClearFloorSeq == nil || len(devices.callsTo("server", "assistant.segment.prepare")) != 1 {
		t.Fatalf("no unique activation: %+v %v", c, err)
	}
}

func TestDirectionClearPreservesConversationRelay(t *testing.T) {
	ctx := t.Context()
	s, _, devices := clearTestFixture(t, proto.StatusIdle, true)
	var ready atomic.Bool
	clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
		switch method {
		case "assistant.segment.prepare":
			return nil, rpc.ErrClosed
		case "assistant.segment.receipt":
			if ready.Load() {
				return map[string]any{"session_id": "empty-chat", "prepared": true}, nil
			}
		}
		return previous(method, raw)
	})
	if status, out := clearTestPost(t, s, "lead-chat", ""); status != http.StatusAccepted {
		t.Fatalf("clear did not wait for preparation: %d %v", status, out)
	}
	if reply, err := s.toolConversationSend(ctx, "side-chat", json.RawMessage(`{"id":"lead-chat","text":"Relay during clear"}`)); err != nil || !strings.Contains(reply, "queued") {
		t.Fatalf("relay was not retained: %q %v", reply, err)
	}
	if calls := devices.callsTo("server", DeviceAssistantSend); len(calls) != 0 {
		t.Fatalf("relay reached the old physical session: %s", calls)
	}
	ready.Store(true)
	if status, out := clearTestPost(t, s, "lead-chat", ""); status != http.StatusOK {
		t.Fatalf("clear did not activate: %d %v", status, out)
	}
	waitFor(t, "relay to reach the new segment", func() bool {
		s.logicalSweep(ctx)
		calls := devices.callsTo("server", DeviceAssistantSend)
		if len(calls) > 1 {
			t.Fatalf("relay duplicated: %s", calls)
		}
		return len(calls) == 1 && strings.Contains(string(calls[0]), `"session_id":"empty-chat"`) && strings.Contains(string(calls[0]), "Relay during clear")
	})
}
