package intentview

import (
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent/validate"
)

// TalosLineFields is getTalosLineFields' answer: the fields of a Talos
// line's configuration from the schema the hub carries for it. ok is false
// for a line it carries none for.
func TalosLineFields(line server.TalosLine) (out server.TalosLineFields, ok bool, err error) {
	if !validate.Supported(string(line)) {
		return out, false, nil
	}
	docs, err := validate.Fields(string(line))
	if err != nil {
		return out, false, err
	}
	out = server.TalosLineFields{Line: line, Documents: make([]server.TalosDocumentFields, 0, len(docs))}
	for _, d := range docs {
		doc := server.TalosDocumentFields{Kind: d.Kind, Fields: make([]server.TalosField, 0, len(d.Fields))}
		if d.APIVersion != "" {
			doc.ApiVersion = &d.APIVersion
		}
		for _, f := range d.Fields {
			field := server.TalosField{Path: f.Path}
			if f.Type != "" {
				field.Type = &f.Type
			}
			if len(f.Values) > 0 {
				field.Values = &f.Values
			}
			if f.Description != "" {
				field.Description = &f.Description
			}
			doc.Fields = append(doc.Fields, field)
		}
		out.Documents = append(out.Documents, doc)
	}
	return out, true, nil
}
