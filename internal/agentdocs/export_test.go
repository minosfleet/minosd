package agentdocs

// PlainOf is the unkeyed summary, for the tests of the external package.
func PlainOf(m Machine) (Summary, error) { return m.plain() }
