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
	// CodeSystemRequired means the command is for the system project
	// only.
	CodeSystemRequired = "system_required"
	// CodeFleetNotFound means the fleet does not exist.
	CodeFleetNotFound = "fleet_not_found"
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
	// CodeProjectNotFound means the project named in a request does not
	// exist.
	CodeProjectNotFound = "project_not_found"
	// CodeProjectExists means a project with that id is already there.
	CodeProjectExists = "project_exists"
	// CodeProjectNotEmpty means the project still holds boxes.
	CodeProjectNotEmpty = "project_not_empty"
	// CodeUnknownProject means the signature names a project the platform
	// does not know.
	CodeUnknownProject = "unknown_project"
	// CodeInvalidSignature means the signature does not match the
	// request.
	CodeInvalidSignature = "invalid_signature"
	// CodeExpiredSignature means the request's date is too far from the
	// platform's clock.
	CodeExpiredSignature = "expired_signature"
	// CodeReplayedRequest means the request's nonce has been seen
	// before: it is a copy of a request that already happened.
	CodeReplayedRequest = "replayed_request"
	// CodeBadRequest means the request does not make sense.
	CodeBadRequest = "bad_request"
	// CodeMemberNotFound means the account is not on the fleet's member
	// list.
	CodeMemberNotFound = "member_not_found"
	// CodeWaitingCapacity means the box has no machine to run on yet.
	//
	// Every machine of the fleet is full, or none of them is there: the
	// box waits for one that has room, and the client is told at once
	// instead of waiting with the platform.
	CodeWaitingCapacity = "waiting_capacity"
	// CodeNoFleet means there is no fleet at all. Only the system project
	// ever sees it: an ordinary project is not told that fleets exist.
	CodeNoFleet = "no_fleet"
	// CodeNoPermission means the account is not allowed to do that at all.
	// It is what an ordinary project is told when it has no fleet to use,
	// and what the system project is told when it is on no member list.
	CodeNoPermission = "no_permission"
	// CodeBoxNotFound means the box does not exist.
	CodeBoxNotFound = "box_not_found"
	// CodeBoxForbidden means the caller may not touch that box.
	CodeBoxForbidden = "box_forbidden"
	// CodeBoxStarting means the box is still starting.
	CodeBoxStarting = "box_starting"
	// CodeBoxStopping means the box is still stopping.
	CodeBoxStopping = "box_stopping"
	// CodeBlockNotFound means the block does not exist.
	CodeBlockNotFound = "block_not_found"
	// CodeBlockConflict means the block is bound or attached.
	CodeBlockConflict = "block_conflict"
	// CodeBlockPublic means a public block may only be forked by the caller.
	CodeBlockPublic = "block_public"
	// CodeBlockWriter means the writer lease or ticket is not valid.
	CodeBlockWriter = "block_writer"
	// CodeBlockRepository means no object store repository is configured.
	CodeBlockRepository = "block_repository"
	// CodeProjectQuotaExceeded means the server already holds as many
	// projects as its configuration allows.
	CodeProjectQuotaExceeded = "project_quota_exceeded"
	// CodeBlockQuotaExceeded means the project already holds as many
	// blocks as the server's configuration allows.
	CodeBlockQuotaExceeded = "block_quota_exceeded"
	// CodeBlockSizeExceeded means the block would be larger than the
	// server's configuration allows.
	CodeBlockSizeExceeded = "block_size_exceeded"
	// CodeRemoveTimeout means the machine did not finish taking a box
	// away in time.
	CodeRemoveTimeout = "remove_timeout"
)
