package memory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/attach"
)

// What this server, which serves no link, says a link would be fetched
// with. They are examples, the same on every run.
const (
	exampleHubURL     = "https://hub.example.invalid"
	exampleAgentImage = "registry.example.invalid/minosd/minosd-agent:v0.0.0@sha256:0000000000000000000000000000000000000000000000000000000000000000"
	// exampleAgentManageImage is the manage mode's image of the example.
	exampleAgentManageImage = "registry.example.invalid/minosd/minosd-agent-manage:v0.0.0@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	examplePin              = "sha256//AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
)

// GetAgentImages reads the example images of the agent, both modes.
func (s *Server) GetAgentImages(context.Context, server.GetAgentImagesRequestObject) (server.GetAgentImagesResponseObject, error) {
	img, manage := exampleAgentImage, exampleAgentManageImage
	return server.GetAgentImages200JSONResponse(server.AgentImages{AgentImage: &img, AgentManageImage: &manage}), nil
}

// exampleLinkCA is the link CA certificate this server shows: an example,
// the same on every run, valid until 2126. Its key was never kept.
const exampleLinkCA = `-----BEGIN CERTIFICATE-----
MIIBfDCCASKgAwIBAgIBATAKBggqhkjOPQQDAjAjMSEwHwYDVQQDExhtaW5vc2Qg
bGluayBDQSAoZXhhbXBsZSkwIBcNMjYwMTAxMDAwMDAwWhgPMjEyNjAxMDEwMDAw
MDBaMCMxITAfBgNVBAMTGG1pbm9zZCBsaW5rIENBIChleGFtcGxlKTBZMBMGByqG
SM49AgEGCCqGSM49AwEHA0IABNqPU9j3j/ygU3det/Rp99zapFEMv6kjg11ekmuE
DZqycUta5caEDDaNOUB1HGquL/rq9LfXpj2a2B4sC54leuejRTBDMA4GA1UdDwEB
/wQEAwICBDASBgNVHRMBAf8ECDAGAQH/AgEAMB0GA1UdDgQWBBRt6KtNupH7zBG5
NvUSwqq0boZaLTAKBggqhkjOPQQDAgNIADBFAiADbnj5sIHnw5rbCFEd3UBsvGW7
XK884U06wteHz04M9wIhAJogNdKxMSIv0klflPFFAMpeNdWDPvvYitoQKPkf8s+N
-----END CERTIFICATE-----
`

// exampleLinkCAFingerprint is the SHA-256 of exampleLinkCA's DER bytes.
const exampleLinkCAFingerprint = "df9757a7d29e60ba4c4eee533479f597f6158c2483d961df57e0ad00bba338a8"

// GetLinkCA reads the example link CA certificate and its fingerprint.
func (s *Server) GetLinkCA(context.Context, server.GetLinkCARequestObject) (server.GetLinkCAResponseObject, error) {
	return server.GetLinkCA200JSONResponse(server.LinkCA{Authority: exampleLinkCA, Fingerprint: exampleLinkCAFingerprint}), nil
}

// GetTalosAccessPatches reads the Talos patches of attach and detach of every
// supported line.
func (s *Server) GetTalosAccessPatches(context.Context, server.GetTalosAccessPatchesRequestObject) (server.GetTalosAccessPatchesResponseObject, error) {
	out := server.TalosAccessPatches{Lines: []server.TalosLinePatches{}}
	for _, line := range attach.Lines {
		on, err := attach.AttachPatch(line)
		if err != nil {
			return nil, err
		}
		off, err := attach.DetachPatch(line)
		if err != nil {
			return nil, err
		}
		out.Lines = append(out.Lines, server.TalosLinePatches{Line: string(line), Attach: string(on), Detach: string(off)})
	}
	return server.GetTalosAccessPatches200JSONResponse(out), nil
}

type attachLink struct {
	server.AttachLink
	hash string
}

// CreateAttachLink issues a one-time attach link. Its address is in this
// response only. This server keeps the hash and serves no fetch.
func (s *Server) CreateAttachLink(_ context.Context, req server.CreateAttachLinkRequestObject) (server.CreateAttachLinkResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	c, ok := s.clusters[req.ClusterId]
	if !ok {
		return server.CreateAttachLink404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	scope := "createAttachLink/" + req.ClusterId
	prev, reqHash, mismatch := s.replay(scope, req.Params.IdempotencyKey, req.Body)
	if mismatch {
		return server.CreateAttachLink422ApplicationProblemPlusJSONResponse(problem(422, idempotencyMismatch)), nil
	}
	if prev != nil {
		return server.CreateAttachLink409ApplicationProblemPlusJSONResponse(problem(409, fmt.Sprintf(
			"attach link %s was already created by an earlier request with this Idempotency-Key, and its address can't be shown again; revoke it and create a new one", prev.createdID))), nil
	}
	ttl := time.Hour
	if req.Body != nil && req.Body.ExpiresInSeconds != nil {
		ttl = time.Duration(*req.Body.ExpiresInSeconds) * time.Second
	}
	if ttl < 15*time.Minute || ttl > 24*time.Hour {
		return server.CreateAttachLink422ApplicationProblemPlusJSONResponse(problem(422, "expiresInSeconds must be from 900 to 86400")), nil
	}
	var patches []server.TalosPatch
	for _, line := range attach.Lines {
		p, err := attach.AttachPatch(line)
		if err != nil {
			return nil, err
		}
		patches = append(patches, server.TalosPatch{Line: string(line), Patch: string(p)})
	}
	// A new link ends the cluster's links that were not fetched.
	var older []string
	for id, o := range s.attachLinks {
		if o.ClusterId == req.ClusterId && o.State == server.AttachLinkActive {
			delete(s.attachLinks, id)
			older = append(older, id)
		}
	}
	slices.Sort(older)
	for _, id := range older {
		s.events.publish(server.ResourceKindAttachLink, id, server.Deleted, req.ClusterId)
	}
	now := s.now()
	secret, hash := newSecret("minosd_attach_")
	l := &attachLink{
		AttachLink: server.AttachLink{Id: s.nextID("al"), ClusterId: req.ClusterId, ExpiresAt: now.Add(ttl), CreatedAt: now, State: server.AttachLinkActive},
		hash:       hash,
	}
	s.attachLinks[l.Id] = l
	s.remember(scope, req.Params.IdempotencyKey, reqHash, nil, l.Id)
	s.events.publish(server.ResourceKindAttachLink, l.Id, server.Created, l.ClusterId)
	versions := []string{}
	if c.Observed != nil && c.Observed.TalosVersions != nil {
		versions = append(versions, c.Observed.TalosVersions...)
	}
	pin := examplePin
	return server.CreateAttachLink201JSONResponse{
		Body: server.AttachLinkIssued{Id: l.Id, ClusterId: l.ClusterId, ExpiresAt: l.ExpiresAt, CreatedAt: l.CreatedAt, State: l.State,
			SecretUrl: exampleHubURL + "/attach/" + secret, FetchTrust: server.FetchTrust{Pin: &pin}, AgentImage: exampleAgentImage,
			TalosPatches: patches, ClusterState: c.Attachment.State, TalosVersions: versions},
		Headers: server.CreateAttachLink201ResponseHeaders{CacheControl: "no-store", Location: apiPrefix + "/clusters/" + l.ClusterId + "/attach-links/" + l.Id},
	}, nil
}

func (s *Server) attachLinkView(l *attachLink) server.AttachLink {
	v := clone(l.AttachLink)
	if v.State == server.AttachLinkActive && !s.now().Before(v.ExpiresAt) {
		v.State = server.AttachLinkExpired
	}
	return v
}

var attachLinkSorts = map[server.AttachLinkSort]sortSpec[server.AttachLink]{
	server.AttachLinkSortCreatedAt:      {key: func(l server.AttachLink) string { return timeKey(l.CreatedAt) }},
	server.AttachLinkSortMinusCreatedAt: {key: func(l server.AttachLink) string { return timeKey(l.CreatedAt) }, desc: true},
	server.AttachLinkSortExpiresAt:      {key: func(l server.AttachLink) string { return timeKey(l.ExpiresAt) }},
	server.AttachLinkSortMinusExpiresAt: {key: func(l server.AttachLink) string { return timeKey(l.ExpiresAt) }, desc: true},
}

// ListAttachLinks lists the attach links of a cluster.
func (s *Server) ListAttachLinks(_ context.Context, req server.ListAttachLinksRequestObject) (server.ListAttachLinksResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ListAttachLinks404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.AttachLinkSortCreatedAt)
	}
	var items []server.AttachLink
	for _, l := range s.attachLinks {
		v := s.attachLinkView(l)
		if v.ClusterId == req.ClusterId && anyOf(p.State, v.State) {
			items = append(items, v)
		}
	}
	page, next, err := paginate(items, func(l server.AttachLink) string { return l.Id }, attachLinkSorts[*p.Sort], signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListAttachLinks400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListAttachLinks200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetAttachLink reads one attach link, without its address.
func (s *Server) GetAttachLink(_ context.Context, req server.GetAttachLinkRequestObject) (server.GetAttachLinkResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	l, ok := s.attachLinks[req.Id]
	if !ok || l.ClusterId != req.ClusterId {
		return server.GetAttachLink404ApplicationProblemPlusJSONResponse(problem(404, "no such attach link in this cluster")), nil
	}
	return server.GetAttachLink200JSONResponse(s.attachLinkView(l)), nil
}

// DeleteAttachLink revokes an attach link.
func (s *Server) DeleteAttachLink(_ context.Context, req server.DeleteAttachLinkRequestObject) (server.DeleteAttachLinkResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	l, ok := s.attachLinks[req.Id]
	if !ok || l.ClusterId != req.ClusterId {
		return server.DeleteAttachLink404ApplicationProblemPlusJSONResponse(problem(404, "no such attach link in this cluster")), nil
	}
	delete(s.attachLinks, req.Id)
	s.events.publish(server.ResourceKindAttachLink, req.Id, server.Deleted, req.ClusterId)
	return server.DeleteAttachLink204Response{}, nil
}

// ErrAttachLinkRefused is the one answer to a fetch of a link that cannot be
// spent.
var ErrAttachLinkRefused = errors.New("attach link refused")

// FetchAttachLink spends an attach link as the hub's fetch does, for tests
// and the development server: it marks the link used and serves no
// manifest. value is the last part of the link's address.
func (s *Server) FetchAttachLink(value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	hash := secretHash(value)
	for _, l := range s.attachLinks {
		if l.hash != hash {
			continue
		}
		now := s.now()
		if l.State != server.AttachLinkActive || !now.Before(l.ExpiresAt) {
			return ErrAttachLinkRefused
		}
		l.State, l.UsedAt = server.AttachLinkUsed, &now
		s.events.publish(server.ResourceKindAttachLink, l.Id, server.Updated, l.ClusterId)
		return nil
	}
	return ErrAttachLinkRefused
}

// ExpireAttachLinks makes every active link of a cluster expire now, as time
// would, for tests and the development server.
func (s *Server) ExpireAttachLinks(clusterID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.clusters[clusterID]; !ok {
		return errors.New("no cluster " + clusterID)
	}
	now := s.now()
	for _, l := range s.attachLinks {
		if l.ClusterId == clusterID && l.State == server.AttachLinkActive && now.Before(l.ExpiresAt) {
			l.ExpiresAt = now
			s.events.publish(server.ResourceKindAttachLink, l.Id, server.Updated, clusterID)
		}
	}
	return nil
}

// GetHub reads an example version of the hub.
func (s *Server) GetHub(context.Context, server.GetHubRequestObject) (server.GetHubResponseObject, error) {
	return server.GetHub200JSONResponse(server.HubInfo{Version: "v0.0.0"}), nil
}
