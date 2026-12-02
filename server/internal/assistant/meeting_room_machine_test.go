package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestMeetingRoomMachineSettingAndView(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	f.mu.Lock()
	f.devices = []Device{
		{ID: "server", Name: "Server", Online: true, Reachable: true, Home: "/home/me"},
		{ID: "workstation", Name: "Workstation", Online: true, Reachable: true, Home: "/home/me"},
	}
	f.sessions["server"] = []proto.Session{
		{MachineID: "server", SessionID: "main-1", Assistant: true, Cwd: "/home/me/.persona/assistant", Status: proto.StatusIdle},
	}
	f.sessions["workstation"] = []proto.Session{
		{MachineID: "workstation", SessionID: "followup-1", Assistant: true, Cwd: "/home/me/.persona/assistant", Status: proto.StatusIdle},
		{MachineID: "workstation", SessionID: "coding-1", Assistant: false, Cwd: "/home/me/code", Status: proto.StatusIdle},
	}
	f.mu.Unlock()
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "main-1" })

	put := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body))
		req.Header.Set(RoleHeader, "full")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		return w
	}

	// Reject unknown machine.
	if w := put(`{"meeting_room_machine_id":"ghost"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown machine: %d %s", w.Code, w.Body.String())
	}

	// Set dedicated non-hub machine.
	if w := put(`{"meeting_room_machine_id":"workstation"}`); w.Code != http.StatusOK {
		t.Fatalf("set meeting_room_machine_id: %d %s", w.Code, w.Body.String())
	}
	if got := s.meetingRoomMachine(ctx); got != "workstation" {
		t.Fatalf("meetingRoomMachine = %q, want workstation", got)
	}

	// GET /api/v1/assistant includes conversations from the configured meeting room machine.
	v := s.view(ctx, false)
	if v.MeetingRoomMachineID != "workstation" {
		t.Fatalf("view.MeetingRoomMachineID = %q, want workstation", v.MeetingRoomMachineID)
	}
	var ids []string
	for _, c := range v.Conversations {
		ids = append(ids, c.MachineID+"/"+c.SessionID)
	}
	if !slices.Contains(ids, "server/main-1") || !slices.Contains(ids, "workstation/followup-1") || slices.Contains(ids, "workstation/coding-1") {
		t.Fatalf("view conversations = %v, want server/main-1 and workstation/followup-1 only", ids)
	}

	// ownConversations also includes non-guest assistant conversations on the meeting room machine.
	own, _, err := s.ownConversations(ctx, false)
	if err != nil {
		t.Fatalf("ownConversations: %v", err)
	}
	var ownIDs []string
	for _, c := range own {
		ownIDs = append(ownIDs, c.MachineID+"/"+c.SessionID)
	}
	if !slices.Contains(ownIDs, "workstation/followup-1") {
		t.Fatalf("ownConversations = %v, want workstation/followup-1", ownIDs)
	}

	// Omitting the field keeps it intact.
	if w := put(`{"notes":"keep"}`); w.Code != http.StatusOK {
		t.Fatalf("unrelated PUT: %d %s", w.Code, w.Body.String())
	}
	if got := s.settings(ctx).MeetingRoomMachineID; got != "workstation" {
		t.Fatalf("unrelated PUT cleared meeting_room_machine_id: %q", got)
	}

	// Clearing back to "" follows the assistant's machine again.
	if w := put(`{"meeting_room_machine_id":""}`); w.Code != http.StatusOK {
		t.Fatalf("clear meeting_room_machine_id: %d %s", w.Code, w.Body.String())
	}
	if got := s.meetingRoomMachine(ctx); got != "server" {
		t.Fatalf("meetingRoomMachine after clear = %q, want server", got)
	}

	// persona_settings assistant.meeting_room_machine sets and clears through approval apply.
	change, err := s.setMeetingRoomMachine(ctx, json.RawMessage(`"workstation"`))
	if err != nil || change == nil || change.apply == nil {
		t.Fatalf("setMeetingRoomMachine: %v %+v", err, change)
	}
	if _, err := change.apply(ctx); err != nil {
		t.Fatalf("apply meeting_room_machine: %v", err)
	}
	if got := s.settings(ctx).MeetingRoomMachineID; got != "workstation" {
		t.Fatalf("after persona_settings apply = %q, want workstation", got)
	}
}

func TestMeetingRoomModelValidatesAgainstConfiguredRoomMachine(t *testing.T) {
	s, f, _ := modelService(t)
	f.mu.Lock()
	f.sessions["workstation"] = nil
	f.devices = []Device{
		{ID: "server", Name: "Server", Online: true, Reachable: true},
		{ID: "workstation", Name: "Workstation", Online: true, Reachable: true},
	}
	f.zshrc = map[string][]proto.Launcher{
		"server": {
			{Name: "claude", Agent: "claude", Assistant: true, Source: "builtin"},
			{Name: "room-cli", Agent: "codex", Assistant: true, Source: "zshrc"},
		},
		"workstation": {
			{Name: "claude", Agent: "claude", Assistant: true, Source: "builtin"},
			{Name: "room-cli", Agent: "claude", Assistant: true, Source: "zshrc"},
		},
	}
	f.mu.Unlock()
	setSettings(t, s, func(v *Settings) {
		v.MachineID = "server"
		v.MeetingRoomMachineID = "workstation"
	})

	p := purposeOf(t, s, purposeMeetingRoom)
	if p.MachineID != "workstation" {
		t.Fatalf("meeting.room purpose MachineID = %q, want workstation", p.MachineID)
	}
	// room-cli is Claude on workstation (even though it is Codex on server), so saving it succeeds.
	if w := modelRequest(s, http.MethodPut, purposeMeetingRoom, `{"revision":0,"provider":"launcher.room-cli"}`); w.Code != http.StatusOK {
		t.Fatalf("PUT meeting.room with workstation claude launcher: %d %s", w.Code, w.Body.String())
	}
}
