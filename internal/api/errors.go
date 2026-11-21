package api

import "fmt"

// Fault is an error the platform reports with a code and an HTTP status.
//
// It lives in this package because it is the vocabulary the three layers
// share: the storage produces it, the HTTP server turns it into a
// response, and the client reads it back out of the error envelope.
//
// The code is what a script should branch on; the message is for people.
type Fault struct {
	// Code is the machine-readable error code.
	Code string
	// Message is the human-readable message.
	Message string
	// Status is the HTTP status the platform answers with.
	Status int
}

// Error implements the error interface.
func (f *Fault) Error() string {
	if f == nil {
		return ""
	}
	return f.Message
}

// NewFault returns a fault with a code and a formatted message.
func NewFault(status int, code, format string, args ...any) *Fault {
	return &Fault{
		Code:    code,
		Message: fmt.Sprintf(format, args...),
		Status:  status,
	}
}

// AsFault returns the fault inside err, if there is one.
//
// The storage wraps faults with context, so the error chain has to be
// walked rather than type-asserted once.
func AsFault(err error) (*Fault, bool) {
	for err != nil {
		if f, ok := err.(*Fault); ok {
			return f, true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return nil, false
		}
		err = u.Unwrap()
	}
	return nil, false
}

// Error codes the platform uses.
//
// They are part of the contract: a script branches on them, so they do
// not change meaning once they are published.
const (
	// CodeAdminRequired means the command is for administrators only.
	CodeAdminRequired = "admin_required"
	// CodeFleetNotFound means the fleet does not exist.
	CodeFleetNotFound = "fleet_not_found"
	// CodeFleetForbidden means the caller may not do that to the fleet.
	CodeFleetForbidden = "fleet_forbidden"
	// CodeFleetExists means a fleet of that name is already there.
	CodeFleetExists = "fleet_exists"
	// CodeFleetNotEmpty means the fleet still holds boxes.
	CodeFleetNotEmpty = "fleet_not_empty"
	// CodeFleetMachineConflict means the fleet may not have another
	// machine.
	//
	// A box cannot be handed over between machines unless every
	// machine of the fleet keeps its fleet directory on a shared
	// filesystem, so a fleet has one machine until that is true of
	// all of them.
	CodeFleetMachineConflict = "fleet_machine_conflict"
	// CodeNodeNotFound means the machine is not in the fleet.
	CodeNodeNotFound = "node_not_found"
	// CodeAccountNotFound means the account named in a member request does
	// not exist.
	CodeAccountNotFound = "account_not_found"
	// CodeMemberNotFound means the account is not on the fleet's member
	// list.
	CodeMemberNotFound = "member_not_found"
	// CodeNoNode means the fleet has no machine to run the box on.
	CodeNoNode = "no_node"
	// CodeWaitingCapacity means the box has no machine to run on yet.
	//
	// Every machine of the fleet is full, or none of them is there: the
	// box waits for one that has room, and the client is told at once
	// instead of waiting with the platform.
	CodeWaitingCapacity = "waiting_capacity"
	// CodeNoFleet means the caller may use no fleet at all. Only an
	// administrator ever sees it: an ordinary account is not told that
	// fleets exist.
	CodeNoFleet = "no_fleet"
	// CodeNoPermission means the account is not allowed to do that at all.
	// It is what an ordinary account is told when it has no fleet to use.
	CodeNoPermission = "no_permission"
	// CodeBoxNotFound means the box does not exist.
	CodeBoxNotFound = "box_not_found"
	// CodeBoxForbidden means the caller may not touch that box.
	CodeBoxForbidden = "box_forbidden"
	// CodeBoxExists means a box of that name is already there.
	CodeBoxExists = "box_exists"
)
