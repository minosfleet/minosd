package link

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/link/clusterca"
	"github.com/minosfleet/minosd/internal/link/content"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
	"github.com/minosfleet/minosd/internal/pki"
)

// The calls of the link are unary calls of the Connect protocol with
// protobuf messages (proto/minosd/link/v1alpha1/link.proto), and a request
// has one form: POST, "application/proto", not compressed, at most
// MaxCallBytes long, or the call's own larger cap for a chunk of a snapshot,
// for the intent, apply and upgrade reports, and for a machine of an import
// read. Everything else is refused
// before the library that decodes a call sees it.
//
// That is narrower than the library allows, on purpose. Its version here
// keeps expanding a compressed message after the message passed the read
// limit, and keeps reading a body that does not end; a request that cannot
// be compressed and a body cut at a hard cap leave neither open.

// RefusedHeader is the response header that names why the link refused a
// request: one of the Refusal values. An agent's client reads the reason
// there, whichever layer refused.
const RefusedHeader = "Minosd-Link-Refused"

const (
	// MaxCallBytes is the largest request body the link reads. A certificate
	// request in the form the hub accepts has under 400 bytes and a join
	// token under 100.
	MaxCallBytes = 16 << 10
	// callTimeout bounds a call from its first byte to its answer.
	callTimeout = 15 * time.Second
	// enrolments is how many enrolments may be in progress at once: the one
	// call a stranger can make.
	enrolments = 8

	callContentType = "application/proto"
)

// encodingHeaders are the headers by which a request says that its body or
// its message is compressed, in any of the protocols the library speaks.
var encodingHeaders = []string{"Content-Encoding", "Connect-Content-Encoding", "Grpc-Encoding"}

// refuse answers a request with a refusal and nothing else, counts it and
// logs it. The log line names the reason, the address and, when a verified
// certificate named one, the cluster; never anything else of a certificate
// and nothing of a request's body.
func (s *Server) refuse(w http.ResponseWriter, r *http.Request, reason Refusal, clusterID string, cause error) {
	s.refused(reason)
	attrs := []any{"reason", string(reason), "remote", r.RemoteAddr}
	if clusterID != "" {
		attrs = append(attrs, "cluster", clusterID)
	}
	switch {
	case cause != nil:
		attrs = append(attrs, "error", cause.Error())
		s.log.ErrorContext(r.Context(), "link: a request was refused: the record of its cluster could not be read", attrs...)
	case r.TLS == nil || len(r.TLS.PeerCertificates) == 0:
		// Anybody can make these: at debug level, so that a stranger
		// cannot fill the log. The metric counts them all the same.
		s.log.DebugContext(r.Context(), "link: a request without a certificate was refused", attrs...)
	default:
		s.log.InfoContext(r.Context(), "link: a request was refused", attrs...)
	}
	w.Header().Set(RefusedHeader, string(reason))
	status, ok := refusalStatus[reason]
	if !ok {
		// A reason without a status of its own is still a refusal.
		status = http.StatusForbidden
	}
	writeJSON(w, status, map[string]string{"refused": string(reason)})
}

// refusedError is a refusal as a call's own answer: an error of the
// protocol that carries the reason in RefusedHeader.
func (s *Server) refusedError(ctx context.Context, reason Refusal, clusterID, remote string) error {
	s.refused(reason)
	attrs := []any{"reason", string(reason), "remote", remote}
	if clusterID != "" {
		attrs = append(attrs, "cluster", clusterID)
		s.log.InfoContext(ctx, "link: a request was refused", attrs...)
	} else {
		// No verified certificate stands behind it: a stranger's, at debug
		// level.
		s.log.DebugContext(ctx, "link: a request without a verified certificate was refused", attrs...)
	}
	err := connect.NewError(refusalCode[reason], errors.New(string(reason)))
	err.Meta().Set(RefusedHeader, string(reason))
	return err
}

// refusalCode is the protocol's code of each refusal a call answers itself.
var refusalCode = map[Refusal]connect.Code{
	RefusedCertificate: connect.CodeUnauthenticated,
	RefusedUnknown:     connect.CodePermissionDenied,
	RefusedRevoked:     connect.CodePermissionDenied,
	RefusedUnavailable: connect.CodeUnavailable,
	RefusedJoin:        connect.CodePermissionDenied,
	RefusedRequest:     connect.CodeInvalidArgument,
	RefusedOverload:    connect.CodeUnavailable,
	RefusedReport:      connect.CodeInvalidArgument,
	RefusedSize:        connect.CodeInvalidArgument,
	// The token counts; what is wrong is where it was brought.
	RefusedOtherCluster: connect.CodeFailedPrecondition,
	// The token counts; what is wrong is the cluster's agents.
	RefusedForm: connect.CodeFailedPrecondition,
	// No call answers these as an error today: a handshake fails before
	// any call, and Busy and Fenced are fields of an answer. They have a
	// code all the same, so that no refusal is ever answered without one.
	RefusedHandshake: connect.CodeUnauthenticated,
	RefusedBusy:      connect.CodeUnavailable,
	RefusedFenced:    connect.CodeAborted,
}

// SnapshotChunkPath is the path of a chunk of a snapshot, one of the calls
// whose request may be larger than MaxCallBytes.
const SnapshotChunkPath = linkv1alpha1connect.AgentLinkSnapshotChunkProcedure

// maxChunkCallBytes is the largest body of a chunk: its content and the
// names and numbers beside it.
const maxChunkCallBytes = content.MaxChunkBytes

// linkCodec is the protobuf codec of the link's calls. A chunk of a
// snapshot is counted on the wire before it is decoded, and a field this
// build does not know is dropped from it (content.Decode); every other
// message is small and is decoded by the library.
type linkCodec struct{}

func (linkCodec) Name() string { return "proto" }

func (linkCodec) Marshal(m any) ([]byte, error) {
	pm, ok := m.(proto.Message)
	if !ok {
		return nil, errors.New("not a protobuf message")
	}
	return proto.Marshal(pm)
}

func (linkCodec) Unmarshal(b []byte, m any) error {
	if chunk, ok := m.(*linkv1alpha1.SnapshotChunkRequest); ok {
		if err := content.Decode(b, chunk); err != nil {
			// The reason names a rule, never the bytes.
			return errors.New("a chunk that is not in the form of one")
		}
		return nil
	}
	pm, ok := m.(proto.Message)
	if !ok {
		return errors.New("not a protobuf message")
	}
	if err := proto.Unmarshal(b, pm); err != nil {
		// The library's text may describe the bytes; the answer does not.
		return errors.New("a message that cannot be read")
	}
	return nil
}

// guarded serves next only to a request in the one form the link takes, with
// a deadline on its connection and a hard cap on its body.
func (s *Server) guarded(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clusterID := ""
		if id, ok := Identity(r.Context()); ok {
			clusterID = id.ClusterID
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			s.refuse(w, r, RefusedRequest, clusterID, nil)
			return
		}
		if r.Header.Get("Content-Type") != callContentType {
			s.refuse(w, r, RefusedRequest, clusterID, nil)
			return
		}
		for _, h := range encodingHeaders {
			for _, v := range r.Header.Values(h) {
				if strings.TrimSpace(v) != "identity" {
					s.refuse(w, r, RefusedRequest, clusterID, nil)
					return
				}
			}
		}
		limit := int64(MaxCallBytes)
		large := false
		switch r.URL.Path {
		case SnapshotChunkPath:
			limit, large = maxChunkCallBytes, true
		case IntentReportPath:
			limit, large = maxIntentReportBytes, true
		case ApplyProgressPath:
			limit, large = maxApplyProgressBytes, true
		case UpgradeProgressPath:
			limit, large = int64(maxUpgradeProgressBytes), true
		case UpgradeCheckReportPath:
			limit, large = maxUpgradeCheckBytes, true
		case ConfigImportReadPath:
			limit, large = maxConfigImportReadBytes, true
		case IntentMatchPath:
			// A match of members: one of a cluster at a time, as a report.
			limit, large = maxIntentMatchBytes, true
		}
		if large && clusterID != "" {
			// One chunk, one comparison, one apply report, one upgrade
			// report and one machine of an import read of a cluster at a
			// time, from
			// before its body is read: a decoded chunk takes several times
			// its size, and the agent sends them one after the other. A
			// second one at the same moment does not wait: it is refused
			// (a chunk and a report come again; an import read ends, and
			// the owner asks for another).
			key := busyKey(clusterID, r.URL.Path)
			s.chunksMu.Lock()
			busy := s.chunks[key]
			if !busy {
				s.chunks[key] = true
			}
			s.chunksMu.Unlock()
			if busy {
				s.refuse(w, r, RefusedOverload, clusterID, nil)
				return
			}
			defer func() {
				s.chunksMu.Lock()
				delete(s.chunks, key)
				s.chunksMu.Unlock()
			}()
		}
		if r.ContentLength > limit {
			s.refuse(w, r, RefusedRequest, clusterID, nil)
			return
		}
		// A deadline on the connection, for reading the body and for
		// writing the answer: the context alone does not end a read that
		// waits for a peer that sends nothing. A writer that cannot take a
		// deadline is not served.
		deadline := time.Now().Add(callTimeout)
		rc := http.NewResponseController(w)
		if rc.SetReadDeadline(deadline) != nil || rc.SetWriteDeadline(deadline.Add(5*time.Second)) != nil {
			s.refuse(w, r, RefusedUnavailable, clusterID, nil)
			return
		}
		ctx, cancel := context.WithDeadline(r.Context(), deadline)
		defer cancel()
		r = r.WithContext(ctx)
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		next.ServeHTTP(w, r)
	})
}

// handlerOptions are the library's settings of every call: no compression
// in either direction, a read limit of maxBytes, and a panic that
// answers "internal" and logs nothing of what panicked, which may hold what
// an agent sent.
func (s *Server) handlerOptions(maxBytes int) []connect.HandlerOption {
	return []connect.HandlerOption{
		connect.WithReadMaxBytes(maxBytes),
		connect.WithCodec(linkCodec{}),
		connect.WithCompression("gzip", nil, nil),
		connect.WithRecover(func(ctx context.Context, spec connect.Spec, _ http.Header, _ any) error {
			s.log.LogAttrs(ctx, slog.LevelError, "link: a call panicked", slog.String("call", spec.Procedure))
			return connect.NewError(connect.CodeInternal, errors.New("internal"))
		}),
	}
}

// EnrolPath is the one path a connection without a client certificate is
// served.
const EnrolPath = linkv1alpha1connect.AgentEnrolmentEnrolProcedure

// EnrolMachinesPath and PickupPath are the two other calls a connection
// without a client certificate is served: the owner's binding of the agents
// of a cluster whose agents Talos runs, and an agent's collection of its
// first certificate.
const (
	EnrolMachinesPath = linkv1alpha1connect.AgentEnrolmentEnrolMachinesProcedure
	PickupPath        = linkv1alpha1connect.AgentEnrolmentPickupProcedure
)

// enrolHandler is what a connection without a client certificate reaches:
// the enrolment call, in the link's one form. How many enrolments work at
// once is bounded where the work starts (enrol), not here: a request whose
// body has not arrived yet holds no slot.
func (s *Server) enrolHandler() http.Handler {
	_, calls := linkv1alpha1connect.NewAgentEnrolmentHandler(enrolService{s}, s.handlerOptions(MaxCallBytes)...)
	return s.guarded(calls)
}

// linkHandler is the calls of an enrolled agent. It is mounted behind the
// check of the caller's certificate (authenticated). The library's read
// limit is that of the largest call; the cap on the body in guarded is each
// call's own.
func (s *Server) linkHandler() (string, http.Handler) {
	path, calls := linkv1alpha1connect.NewAgentLinkHandler(linkService{s}, s.handlerOptions(max(maxChunkCallBytes, maxIntentReportBytes, maxApplyProgressBytes, maxUpgradeProgressBytes, maxUpgradeCheckBytes, maxConfigImportReadBytes, maxIntentMatchBytes))...)
	return path, s.guarded(calls)
}

type enrolService struct{ s *Server }

func (e enrolService) Enrol(ctx context.Context, req *connect.Request[linkv1alpha1.EnrolRequest]) (*connect.Response[linkv1alpha1.EnrolResponse], error) {
	cert, err := e.s.enrol(ctx, req.Msg.GetJoinToken(), req.Msg.GetCertificateRequest(), clusterca.Said(req.Msg.GetKubernetesCa()), req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&linkv1alpha1.EnrolResponse{Certificate: cert}), nil
}

func (e enrolService) EnrolMachines(ctx context.Context, req *connect.Request[linkv1alpha1.EnrolMachinesRequest]) (*connect.Response[linkv1alpha1.EnrolMachinesResponse], error) {
	bound, err := e.s.enrolMachines(ctx, req.Msg.GetJoinToken(), req.Msg.GetCertificateRequests(), clusterca.Said(req.Msg.GetKubernetesCa()), req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(boundAgents(bound)), nil
}

func (e enrolService) Pickup(ctx context.Context, req *connect.Request[linkv1alpha1.PickupRequest]) (*connect.Response[linkv1alpha1.PickupResponse], error) {
	cert, err := e.s.pickup(ctx, req.Msg, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&linkv1alpha1.PickupResponse{Certificate: cert}), nil
}

type linkService struct{ s *Server }

// caller is the identity the certificate check verified for this request.
// A call that has none was not mounted behind the check: it is refused.
func (l linkService) caller(ctx context.Context, remote string) (pki.AgentIdentity, error) {
	id, ok := Identity(ctx)
	if !ok {
		return pki.AgentIdentity{}, l.s.refusedError(ctx, RefusedCertificate, "", remote)
	}
	return id, nil
}

func (l linkService) Renew(ctx context.Context, req *connect.Request[linkv1alpha1.RenewRequest]) (*connect.Response[linkv1alpha1.RenewResponse], error) {
	id, err := l.caller(ctx, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	cert, err := l.s.renew(ctx, id, presentedCertificate(ctx), req.Msg.GetCertificateRequest(), req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&linkv1alpha1.RenewResponse{Certificate: cert}), nil
}

func (l linkService) Hello(ctx context.Context, req *connect.Request[linkv1alpha1.HelloRequest]) (*connect.Response[linkv1alpha1.HelloResponse], error) {
	id, err := l.caller(ctx, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	resp, err := l.s.hello(ctx, id, req.Msg, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}

func (l linkService) SnapshotChunk(ctx context.Context, req *connect.Request[linkv1alpha1.SnapshotChunkRequest]) (*connect.Response[linkv1alpha1.SnapshotChunkResponse], error) {
	id, err := l.caller(ctx, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	resp, err := l.s.snapshotChunk(ctx, id, req.Msg, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}

func (l linkService) Leave(ctx context.Context, req *connect.Request[linkv1alpha1.LeaveRequest]) (*connect.Response[linkv1alpha1.LeaveResponse], error) {
	id, err := l.caller(ctx, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	resp, err := l.s.leave(ctx, id, req.Msg, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}

func (l linkService) HandOver(ctx context.Context, req *connect.Request[linkv1alpha1.HandOverRequest]) (*connect.Response[linkv1alpha1.HandOverResponse], error) {
	id, err := l.caller(ctx, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	resp, err := l.s.handOver(ctx, id, req.Msg, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}

func (l linkService) Intent(ctx context.Context, req *connect.Request[linkv1alpha1.IntentRequest]) (*connect.Response[linkv1alpha1.IntentResponse], error) {
	id, err := l.caller(ctx, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	resp, err := l.s.intent(ctx, id, req.Msg, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}

func (l linkService) IntentReport(ctx context.Context, req *connect.Request[linkv1alpha1.IntentReportRequest]) (*connect.Response[linkv1alpha1.IntentReportResponse], error) {
	id, err := l.caller(ctx, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	resp, err := l.s.intentReportAnswer(ctx, id, req.Msg, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}

func (l linkService) ApplyPoll(ctx context.Context, req *connect.Request[linkv1alpha1.ApplyPollRequest]) (*connect.Response[linkv1alpha1.ApplyPollResponse], error) {
	id, err := l.caller(ctx, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	resp, err := l.s.applyPoll(ctx, id, req.Msg, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}

func (l linkService) ApplyProgress(ctx context.Context, req *connect.Request[linkv1alpha1.ApplyProgressRequest]) (*connect.Response[linkv1alpha1.ApplyProgressResponse], error) {
	id, err := l.caller(ctx, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	resp, err := l.s.applyProgress(ctx, id, req.Msg, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}

func (l linkService) ApplyWait(ctx context.Context, req *connect.Request[linkv1alpha1.ApplyWaitRequest]) (*connect.Response[linkv1alpha1.ApplyWaitResponse], error) {
	id, err := l.caller(ctx, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	resp, err := l.s.applyWait(ctx, id, req.Msg, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}

// busyKey names a call of a cluster that is on its way through the hub.
func busyKey(clusterID, path string) string { return clusterID + "\x00" + path }

func (l linkService) ReadFailed(ctx context.Context, req *connect.Request[linkv1alpha1.ReadFailedRequest]) (*connect.Response[linkv1alpha1.ReadFailedResponse], error) {
	id, err := l.caller(ctx, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	resp, err := l.s.readFailed(ctx, id, req.Msg, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}

func (l linkService) IntentMatch(ctx context.Context, req *connect.Request[linkv1alpha1.IntentMatchRequest]) (*connect.Response[linkv1alpha1.IntentMatchResponse], error) {
	id, err := l.caller(ctx, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	resp, err := l.s.intentMatch(ctx, id, req.Msg, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}

// renewPath is the path of Renew: a renewal under a replaced key is judged
// by the rule of the keys, not refused by the check of every call.
const renewPath = linkv1alpha1connect.AgentLinkRenewProcedure
