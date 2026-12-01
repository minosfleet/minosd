// Package report puts what the agent observed into the form of the link: the
// content of the chunks of a snapshot. It is apart from package observe,
// which reads the cluster and imports nothing of the link.
package report

import (
	"errors"

	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// Chunk is the content of one chunk of a snapshot on the link.
type Chunk struct {
	Objects  []*linkv1alpha1.ObservedObject
	Problems []*linkv1alpha1.Problem
}

// chunkHeadroom is what the fields of a chunk beside its content may take
// on the wire: the session, the stream, the snapshot's id and the rest.
const chunkHeadroom = 1024

// Chunks puts the snapshot into the form of the link, in chunks that each
// stay within what the hub takes of one. A snapshot of nothing is one empty
// chunk. It is an error when a digest was made with another key generation
// than the snapshot's (the hub reads every digest of a chunk as one of the
// chunk's generation), and when one object alone is larger than a chunk.
func Chunks(s observe.Snapshot) ([]Chunk, error) {
	const room = content.MaxChunkBytes - chunkHeadroom
	var (
		out    []Chunk
		cur    Chunk
		size   int
		fields int
	)
	flush := func() {
		out = append(out, cur)
		cur, size, fields = Chunk{}, 0, 0
	}
	for _, o := range s.Objects {
		w := &linkv1alpha1.ObservedObject{Machine: o.Machine, Kind: o.Kind}
		var err error
		if !o.Name.IsZero() {
			if w.Name, err = wireValue(s, o.Name); err != nil {
				return nil, err
			}
		}
		w.Fields = make([]*linkv1alpha1.ObservedField, len(o.Fields))
		for i, f := range o.Fields {
			v, err := wireValue(s, f.Value)
			if err != nil {
				return nil, err
			}
			w.Fields[i] = &linkv1alpha1.ObservedField{Path: f.Path, Value: v, Setting: f.Setting}
		}
		// The bytes of the object and of its tag and length in the chunk.
		n := proto.Size(w) + 8
		if n > room || len(w.Fields) > content.MaxChunkFields {
			return nil, errors.New("report: one object is larger than a chunk of a snapshot")
		}
		if size+n > room || len(cur.Objects) == content.MaxChunkObjects || fields+len(w.Fields) > content.MaxChunkFields {
			flush()
		}
		cur.Objects = append(cur.Objects, w)
		size += n
		fields += len(w.Fields)
	}
	for _, p := range s.Problems {
		w := &linkv1alpha1.Problem{Machine: p.Machine, What: p.What, Code: p.Code}
		n := proto.Size(w) + 8
		if size+n > room || len(cur.Problems) == content.MaxChunkProblems {
			flush()
		}
		cur.Problems = append(cur.Problems, w)
		size += n
	}
	if len(out) == 0 || len(cur.Objects)+len(cur.Problems) > 0 {
		flush()
	}
	if len(out) > content.MaxChunks {
		return nil, errors.New("report: the snapshot has more chunks than the hub takes of one")
	}
	return out, nil
}

func wireValue(s observe.Snapshot, v observe.Value) (*linkv1alpha1.ObservedValue, error) {
	switch v.Kind {
	case observe.KindClear:
		return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Clear{Clear: v.Clear}}, nil
	case observe.KindDigest:
		if v.KeyGen != s.KeyGen {
			return nil, errors.New("report: a digest of another key generation than its snapshot's; nothing is sent")
		}
		return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Digest{Digest: v.Digest[:]}}, nil
	case observe.KindWithheld:
		w := linkv1alpha1.Withheld_WITHHELD_UNREADABLE
		if v.Withheld == observe.WithheldSecret {
			w = linkv1alpha1.Withheld_WITHHELD_SECRET
		}
		return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Withheld{Withheld: w}}, nil
	}
	return nil, errors.New("report: a value without a form; nothing is sent")
}
