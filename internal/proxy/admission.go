// Per-model admission gate wiring (ticket #33): the queue state lives in
// internal/admission; this file derives a candidate's gate config from its
// resolved row and exposes the nil-safe queue views the live/utilization
// surfaces read.
package proxy

import (
	"llm-relay/internal/admission"
	"llm-relay/internal/store"
)

// admissionSpec derives one candidate's gate config from its resolved model
// row + backend. The backend owner (backends.owner_user_id) is the fast-pass
// owner; a synthetic (materialized peer://hub://) backend carries no local
// owner — ownership of federated hardware lives on the peers row — so the
// fast-pass never favours a remote identity: transit/consumed traffic is
// ordinary user traffic for the gate.
func admissionSpec(mem store.GroupMember) admission.Spec {
	s := admission.Spec{ModelID: mem.ModelID}
	if mem.Model != nil {
		s.ConcurrencyLimit = mem.Model.ConcurrencyLimit
		s.FastpassMode = mem.Model.FastpassMode
		s.FastpassUserIDs = mem.Model.FastpassUserIDs
		s.FastpassSchedule = mem.Model.FastpassSchedule
		s.FastpassLimit = mem.Model.FastpassLimit
		s.FastpassSlots = mem.Model.FastpassSlots
	}
	if mem.Backend != nil && mem.Backend.OwnerUserID != nil {
		s.OwnerUserID = *mem.Backend.OwnerUserID
	}
	return s
}

// queueSnapshots is the nil-safe batch queue view for one poll pass: ONE
// lock acquisition for every row instead of one per row (ticket #33 reviewer
// round, finding 10). Manager.Snapshots is itself nil-safe.
func (h *Handler) queueSnapshots(ids []int64, userID int64) map[int64]admission.QueueState {
	return h.Admission.Snapshots(ids, userID)
}
