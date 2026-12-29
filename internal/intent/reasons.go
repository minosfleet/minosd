package intent

// Reason is why a part of a text is refused: the values of the contract's
// IntentRefusalReason, kept here so that the agent, which builds this
// package in, does not take the API's generated server with it.
type Reason string

// The reasons, as the contract names them.
const (
	ReasonDuplicateDocument Reason = "duplicateDocument"
	ReasonEmpty             Reason = "empty"
	ReasonJson6902          Reason = "json6902"
	ReasonKeyMaterial       Reason = "keyMaterial"
	ReasonLimit             Reason = "limit"
	ReasonNotConfigDocument Reason = "notConfigDocument"
	ReasonNotYaml           Reason = "notYaml"
	ReasonPatchDirective    Reason = "patchDirective"
	ReasonRedactedPath      Reason = "redactedPath"
	ReasonSecretField       Reason = "secretField"
	ReasonKeptMisplaced     Reason = "keptMisplaced"
	ReasonIdentityValue     Reason = "identityValue"
	ReasonOwnedByUpgrades   Reason = "ownedByUpgrades"
	ReasonHeaderOnly        Reason = "headerOnly"
	ReasonUnknownField      Reason = "unknownField"
	ReasonInvalidValue      Reason = "invalidValue"
	ReasonAgentDocument     Reason = "agentDocument"
)

// Part is a refused part of a text: its line, its field path when known,
// and the reason.
type Part struct {
	Line   int32
	Path   *string
	Reason Reason
}
