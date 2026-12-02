package linkclient

import (
	"context"
	"regexp"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/agentimage"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// UpdateOffer is an agent update the owner asked for through the API:
// change the image of the agent's own container to Image. The agent checks
// it again before it changes anything (internal/agent/apply).
type UpdateOffer struct {
	Request string
	Image   string
	// Bundle is the Sigstore bundle of the image's signature, which the
	// hub relays and the agent checks; at most agentimage.MaxBundle.
	Bundle []byte
}

var updateForm = regexp.MustCompile(`^au-[0-9a-f]{24}$`)

// updateRefusalForm is the form of a refusal's word; that it is of the
// closed list is the hub's to hold.
var updateRefusalForm = regexp.MustCompile(`^[A-Za-z]{1,32}$`)

// imageIf is image when cond holds and image is of the pinned form, else "".
func imageIf(cond bool, image string) string {
	if !cond || agentimage.Valid(image) != nil {
		return ""
	}
	return image
}

// updateOffer reads the update reply of ApplyPoll: an offer of another form
// is not an answer of the protocol and is not run.
func updateOffer(o *linkv1alpha1.AgentUpdateOffer) (ApplyOffer, bool, error) {
	if !updateForm.MatchString(o.GetRequest()) || agentimage.Valid(o.GetImage()) != nil || len(o.GetBundle()) > agentimage.MaxBundle {
		return ApplyOffer{}, false, ErrBadAnswer
	}
	return ApplyOffer{Update: &UpdateOffer{Request: o.GetRequest(), Image: o.GetImage(), Bundle: append([]byte(nil), o.GetBundle()...)}}, true, nil
}

// ReportUpdate says what the agent did with an agent update, in the session
// of the epoch and the stream: refused is "" when it changed its image, or
// a word of the closed list. ErrApplyUnknown: the hub has no such update
// offered in this session. ErrFenced and ErrUnimplemented as for ApplyPoll.
func (c *Client) ReportUpdate(ctx context.Context, epoch uint64, stream, request, refused string) error {
	if _, err := c.ready(); err != nil {
		return err
	}
	if !updateForm.MatchString(request) || (refused != "" && !updateRefusalForm.MatchString(refused)) {
		return ErrBadAnswer
	}
	ctx, try := newAttempt(ctx)
	resp, err := c.link.AgentUpdateReport(ctx, connect.NewRequest(&linkv1alpha1.AgentUpdateReportRequest{Epoch: epoch, Stream: stream, Request: request, Refused: refused}))
	if err != nil {
		return unimplemented(try, "agent update report", err)
	}
	switch resp.Msg.GetReply().(type) {
	case *linkv1alpha1.AgentUpdateReportResponse_Taken:
		return nil
	case *linkv1alpha1.AgentUpdateReportResponse_Unknown:
		return ErrApplyUnknown
	case *linkv1alpha1.AgentUpdateReportResponse_Fenced:
		return ErrFenced
	}
	return ErrBadAnswer
}
