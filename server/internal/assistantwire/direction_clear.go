package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

func init() { Routes = append(Routes, "POST /api/v1/assistant/conversations/{id}/clear") }

type DirectionClearOperationID string
type SegmentTurnID string

type SegmentTurnRefusal string

const (
	SegmentTurnChanged      SegmentTurnRefusal = "segment_turn_changed"
	SegmentTurnUnverified   SegmentTurnRefusal = "segment_turn_unverified"
	SegmentConfirmExpired   SegmentTurnRefusal = "segment_confirmation_expired"
	SegmentInteraction      SegmentTurnRefusal = "segment_interaction_pending"
	SegmentBackground       SegmentTurnRefusal = "segment_background_work"
	SegmentBusy             SegmentTurnRefusal = CodeConversationBusy
	SegmentInterruptUnknown SegmentTurnRefusal = "segment_interrupt_unconfirmed"
)

// DirectionClearRequest identifies one attempt at clearing a direction's conversation.
type DirectionClearRequest struct {
	MachineID         wireids.MachineID         `json:"machine_id"`
	OperationID       DirectionClearOperationID `json:"operation_id"`
	ExpectedEpoch     int64                     `json:"expected_epoch"`
	ConfirmationToken string                    `json:"confirmation_token,omitempty"`
}

// DirectionClearTurn is the current state reported by the node.
type DirectionClearTurn struct {
	Status    string             `json:"status"`
	TurnID    SegmentTurnID      `json:"turn_id,omitempty"`
	ExpiresAt *time.Time         `json:"expires_at,omitempty"`
	Reason    SegmentTurnRefusal `json:"reason,omitempty"`
}

// DirectionClearResponse is the operation receipt or a refusal with current state.
type DirectionClearResponse struct {
	OperationID       DirectionClearOperationID `json:"operation_id"`
	Epoch             int64                     `json:"epoch,omitempty"`
	Phase             string                    `json:"phase,omitempty"`
	Code              string                    `json:"code,omitempty"`
	Message           string                    `json:"message,omitempty"`
	State             *DirectionClearTurn       `json:"state,omitempty"`
	ConfirmationToken string                    `json:"confirmation_token,omitempty"`
	History           string                    `json:"history,omitempty"`
	ClearFloorAt      *time.Time                `json:"clear_floor_at,omitempty"`
	ClearFloorSeq     *int                      `json:"clear_floor_seq,omitempty"`
}
