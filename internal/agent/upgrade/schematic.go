package upgrade

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"regexp"

	"go.yaml.in/yaml/v4"
)

// MaxSchematic is the largest schematic text read from the factory: one of
// official extensions only is well under a kilobyte.
const MaxSchematic = 64 << 10

// maxExtensions bounds the official extensions a named schematic may list.
const maxExtensions = 64

// extensionForm is an official extension as a schematic names it
// ("siderolabs/iscsi-tools").
var extensionForm = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}/[a-z0-9][a-z0-9._-]{0,126}$`)

// extensionsOnly is the one shape of a schematic the engine takes: official
// system extensions and nothing else. The factory's own type holds more
// (an overlay, extra kernel arguments, META, an embedded machine
// configuration, a bootloader, secure boot and disk image options, an
// owner); any of them, or any field this type does not know, fails the
// strict decode.
type extensionsOnly struct {
	Customization struct {
		SystemExtensions struct {
			OfficialExtensions []string `yaml:"officialExtensions"`
		} `yaml:"systemExtensions"`
	} `yaml:"customization"`
}

// extensionsOf checks the factory's text of the schematic id: its id is the
// SHA-256 of that text, as the factory computes it from the schematic's
// canonical form (the factory is not trusted for the id), and it holds
// official system extensions only. ok is false for any other.
func extensionsOf(id string, text []byte) (extensions []string, ok bool) {
	sum := sha256.Sum256(text)
	if hex.EncodeToString(sum[:]) != id {
		return nil, false
	}
	dec := yaml.NewDecoder(bytes.NewReader(text))
	dec.KnownFields(true)
	var s extensionsOnly
	if err := dec.Decode(&s); err != nil {
		return nil, false
	}
	// One document only.
	var more any
	if err := dec.Decode(&more); !errors.Is(err, io.EOF) {
		return nil, false
	}
	ext := s.Customization.SystemExtensions.OfficialExtensions
	if len(ext) > maxExtensions {
		return nil, false
	}
	for _, x := range ext {
		if !extensionForm.MatchString(x) {
			return nil, false
		}
	}
	return ext, true
}

// schematicText reads a schematic from the factory, again every Poll for up
// to ReadRetry while the factory does not answer.
func (r *run) schematicText(ctx context.Context, id string) (text []byte, err error) {
	e := r.e
	_ = e.reread(ctx, func() Reason {
		rctx, cancel := context.WithTimeout(ctx, e.cfg.FetchTimeout)
		defer cancel()
		if text, err = e.cfg.Registry.Schematic(rctx, id); errors.Is(err, ErrRegistryUnreachable) {
			return ReasonRegistry
		}
		return ""
	}, ReasonRegistry)
	return text, err
}

// ownOnlyExtensions reads a machine's own schematic from the factory, once
// per schematic (seen keeps the answers), and says "" when it holds
// official system extensions only: a named schematic may then replace it.
// Any other answer refuses the request (ownSchematicNotExtensionsOnly, or
// registryUnreachable when the factory could not be read).
func (r *run) ownOnlyExtensions(ctx context.Context, own string, seen map[string]Reason) Reason {
	if why, ok := seen[own]; ok {
		return why
	}
	e := r.e
	text, err := r.schematicText(ctx, own)
	why := Reason("")
	switch {
	case errors.Is(err, ErrRegistryUnreachable):
		why = ReasonRegistry
	case err != nil || len(text) > MaxSchematic:
		why = ReasonOwnNotExtensionsOnly
	default:
		if _, ok := extensionsOf(own, text); !ok {
			why = ReasonOwnNotExtensionsOnly
		}
	}
	if why != "" {
		e.cfg.Log.Warn("agent: upgrade: a machine's own schematic holds more than official system extensions, or cannot be read: a named schematic would remove it",
			"schematic", own, "reason", string(why))
	}
	seen[own] = why
	return why
}

// namedSchematic reads the request's named schematic from the factory and
// checks it (extensionsOf), before any machine changes: "" when it may be
// installed.
func (r *run) namedSchematic(ctx context.Context) Reason {
	e := r.e
	text, err := r.schematicText(ctx, r.req.Schematic)
	switch {
	case errors.Is(err, ErrNotFound):
		return ReasonNoInstaller
	case errors.Is(err, ErrSchematicTooLarge) || (err == nil && len(text) > MaxSchematic):
		e.cfg.Log.Warn("agent: upgrade: the named schematic is larger than its bound", "schematic", r.req.Schematic)
		return ReasonNotExtensionsOnly
	case err != nil:
		return ReasonRegistry
	}
	ext, ok := extensionsOf(r.req.Schematic, text)
	if !ok {
		e.cfg.Log.Warn("agent: upgrade: the named schematic is not what its id names, or holds more than official system extensions", "schematic", r.req.Schematic)
		return ReasonNotExtensionsOnly
	}
	e.cfg.Log.Info("agent: upgrade: the named schematic holds official system extensions only", "schematic", r.req.Schematic, "extensions", len(ext))
	return ""
}
