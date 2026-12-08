package delivery

import "slices"

// TaskAction names an operation staff may run on a task now. Clients show
// only these; every operation checks again when called.
type TaskAction string

const (
	DoRecordShipment   TaskAction = "RECORD_SHIPMENT"
	DoMarkReady        TaskAction = "MARK_READY"
	DoRecordEvent      TaskAction = "RECORD_EVENT"
	DoClassifyAttempt  TaskAction = "CLASSIFY_ATTEMPT"
	DoClose            TaskAction = "CLOSE"
	DoReceive          TaskAction = "RECEIVE"
	DoConfirmCancelled TaskAction = "CONFIRM_CANCELLED"
	// DoRecordItems: record items of the parcel the carrier lost or damaged.
	DoRecordItems TaskAction = "RECORD_ITEMS"
	// DoRecordFinalFee: record what the carrier finally charged (T05).
	DoRecordFinalFee TaskAction = "RECORD_FINAL_FEE"
)

// Actions lists what staff may do with the task in its current status. The
// handover (outbound pickup) and the counter collection after a closed
// shipment depend on the booking and are offered there.
func (t *Task) Actions() []TaskAction {
	var out []TaskAction
	switch t.Status {
	case StatusPendingCreation, StatusCreationFailed, StatusScheduled:
		out = append(out, DoRecordShipment)
	case StatusCreated:
		out = append(out, DoMarkReady)
	case StatusPickedUp, StatusInTransit, StatusDeliveryFailed, StatusCourierAssigned, StatusPickupFailed, StatusPickupConfirmed, StatusReturnFailed:
		if t.Direction == Outbound || t.Status != StatusPickupConfirmed {
			out = append(out, DoRecordEvent)
		}
	case StatusCancelRequested:
		out = append(out, DoConfirmCancelled)
	case StatusManualReview:
		if a, ok := t.FinalAttempt(); ok && t.AwaitingFollowUp() && a.Fault != FaultUnknown {
			out = append(out, DoClose)
		}
	}
	if t.Direction == Return && slices.Contains([]Status{StatusPickupConfirmed, StatusInTransit, StatusDamaged, StatusManualReview}, t.Status) && !t.AwaitingFollowUp() {
		out = append(out, DoReceive)
	}
	if t.Status != StatusClosedUnfulfilled && slices.ContainsFunc(t.Attempts, func(a Attempt) bool { return a.Fault == FaultUnknown }) {
		out = append(out, DoClassifyAttempt)
	}
	// The parcel is or was with the carrier: it may have lost or damaged
	// items. Which items, and whether that is still possible, the booking
	// decides when the record arrives.
	if slices.Contains([]Status{StatusPickedUp, StatusInTransit, StatusDelivered, StatusDeliveryFailed, StatusPickupConfirmed,
		StatusReturnFailed, StatusDamaged, StatusManualReview, StatusReceivedAtStore}, t.Status) {
		out = append(out, DoRecordItems)
	}
	if t.ProviderShipmentCode != "" && t.ProviderShipmentCode != "manual" {
		out = append(out, DoRecordFinalFee)
	}
	return out
}
