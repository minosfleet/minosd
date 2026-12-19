package linkclient

import (
	"context"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// ReadFailure is why the agent could not read its cluster, from the closed
// list of the protocol: nothing of the error itself is sent.
type ReadFailure int

const (
	// ReadFailureTalosUnreachable: the reader of the Talos API did not
	// open.
	ReadFailureTalosUnreachable ReadFailure = iota + 1
	// ReadFailureNoMachinesListed: no machine to read.
	ReadFailureNoMachinesListed
	// ReadFailureNoDigestKey: no digest key, and nothing is sent without
	// one.
	ReadFailureNoDigestKey
	// ReadFailureReadFailed: any other failure of a read.
	ReadFailureReadFailed
	// ReadFailureNoAPIServerAddresses: no machine to read, and Talos holds
	// no address of an API server.
	ReadFailureNoAPIServerAddresses
)

// String is the reason's word, as the hub and the logs say it.
func (r ReadFailure) String() string {
	switch r {
	case ReadFailureTalosUnreachable:
		return "talosUnreachable"
	case ReadFailureNoMachinesListed:
		return "noMachinesListed"
	case ReadFailureNoDigestKey:
		return "noDigestKey"
	case ReadFailureReadFailed:
		return "readFailed"
	case ReadFailureNoAPIServerAddresses:
		return "noAPIServerAddresses"
	}
	return "unknown"
}

func (r ReadFailure) wire() linkv1alpha1.ReadFailure {
	switch r {
	case ReadFailureTalosUnreachable:
		return linkv1alpha1.ReadFailure_READ_FAILURE_TALOS_UNREACHABLE
	case ReadFailureNoMachinesListed:
		return linkv1alpha1.ReadFailure_READ_FAILURE_NO_MACHINES_LISTED
	case ReadFailureNoDigestKey:
		return linkv1alpha1.ReadFailure_READ_FAILURE_NO_DIGEST_KEY
	case ReadFailureNoAPIServerAddresses:
		return linkv1alpha1.ReadFailure_READ_FAILURE_NO_API_SERVER_ADDRESSES
	}
	return linkv1alpha1.ReadFailure_READ_FAILURE_READ_FAILED
}

// ReadFailed says, in the session of the epoch and the stream, that the
// agent could not read its cluster, and why. nil means that the hub keeps
// the reason until the next snapshot; ErrFenced that the session is not the
// active one, and nothing changed; ErrUnimplemented that the hub has no such
// call. A reason off the list is sent as ReadFailureReadFailed.
func (c *Client) ReadFailed(ctx context.Context, epoch uint64, stream string, reason ReadFailure) error {
	if _, err := c.ready(); err != nil {
		return err
	}
	ctx, try := newAttempt(ctx)
	resp, err := c.link.ReadFailed(ctx, connect.NewRequest(&linkv1alpha1.ReadFailedRequest{Epoch: epoch, Stream: stream, Reason: reason.wire()}))
	if err != nil {
		return unimplemented(try, "read failed", err)
	}
	switch resp.Msg.GetReply().(type) {
	case *linkv1alpha1.ReadFailedResponse_Noted:
		return nil
	case *linkv1alpha1.ReadFailedResponse_Fenced:
		return ErrFenced
	}
	return ErrBadAnswer
}
