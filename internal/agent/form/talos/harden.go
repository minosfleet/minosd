package talos

import "errors"

// ErrHarden is Harden's failure: the agent does not start.
var ErrHarden = errors.New("talos form: the process cannot be made non-dumpable with no core file, so the agent does not start: its keys would be less guarded than its document says")
