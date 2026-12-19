package intent

import "github.com/minosfleet/minosd/internal/talosbase"

// The reasons CheckSettings gives.
const (
	// SettingsSecret: the values hold what Talos redacts or a private key
	// (the identity too, where a check calls it so).
	SettingsSecret = "secretInSettings"
	// SettingsUnreadable: the text is not settings, or the check refuses
	// its values for another reason.
	SettingsUnreadable = "unreadable"
)

// CheckSettings judges a settings text (talosbase's form: Talos patch
// documents with !replace and !remove) as the hub judges an intent's
// patches before it keeps any: "" when it may be kept, else the reason.
// Only the values are judged; the deletions hold no value. The agent runs
// it before it sends settings, and the hub again before it keeps them.
func CheckSettings(text string, redact Redaction) string {
	s, err := talosbase.Compile([]byte(text))
	if err != nil {
		return SettingsUnreadable
	}
	if len(s.Sets) == 0 {
		return ""
	}
	_, refused := CheckDetailedWith(string(s.Sets), redact)
	why := ""
	for _, r := range refused {
		switch r.Part.Reason {
		case ReasonSecretField, ReasonRedactedPath, ReasonKeyMaterial, ReasonIdentityValue:
			return SettingsSecret
		default:
			why = SettingsUnreadable
		}
	}
	return why
}
