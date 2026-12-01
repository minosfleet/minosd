package apiserver

import (
	"context"
	"errors"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/store"
)

// LoginExchanger turns the one-time code of a `minosctl login` into a token:
// the hub's sign-in (auth.SignIn), which made the code.
type LoginExchanger interface {
	ExchangeLoginCode(ctx context.Context, code, verifier string, port int) (secret string, row store.Token, err error)
}

// ExchangeLoginCode finishes `minosctl login`. The contract takes no
// credential for it: the code and the verifier are the credential, and the
// exchanger checks them. Every code that does not work gets the same 400.
func (s *Server) ExchangeLoginCode(ctx context.Context, req server.ExchangeLoginCodeRequestObject) (server.ExchangeLoginCodeResponseObject, error) {
	refused := server.ExchangeLoginCode400ApplicationProblemPlusJSONResponse(problem(400, auth.LoginCodeRefusedDetail))
	if s.login == nil {
		s.log.InfoContext(ctx, "login code refused", "reason", "this hub has no sign-in")
		return refused, nil
	}
	secret, row, err := s.login.ExchangeLoginCode(ctx, req.Body.Code, req.Body.CodeVerifier, int(req.Body.Port))
	switch {
	case errors.Is(err, auth.ErrLoginCodeRefused):
		return refused, nil
	case err != nil:
		// The code is used up: minosctl starts again.
		s.log.WarnContext(ctx, "a login token could not be issued", "error", err.Error())
		return server.ExchangeLoginCode503ApplicationProblemPlusJSONResponse(problem(503,
			"the hub could not issue the token now; run minosctl login again")), nil
	}
	v, err := tokenView(row)
	if err != nil {
		return nil, err
	}
	return server.ExchangeLoginCode200JSONResponse{
		Body: server.TokenIssued{Id: v.Id, Description: v.Description, Role: v.Role, Scope: v.Scope, ClusterIds: v.ClusterIds,
			ExpiresAt: v.ExpiresAt, CreatedAt: v.CreatedAt, CreatedBy: v.CreatedBy, Kind: v.Kind, Secret: secret},
		Headers: server.ExchangeLoginCode200ResponseHeaders{CacheControl: "no-store"},
	}, nil
}
