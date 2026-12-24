package intentview

// Why a cluster's first intent is refused: a text alone does not say which
// defaults it is a difference from. The refusal names the ways to start.
const (
	StartNeedsContract = "a new intent says the Talos version whose defaults it is a difference from: import the cluster's configuration (createConfigImport), or send contract"
	LayerNeedsIntent   = "the cluster has no intent to add a layer to: import its configuration (createConfigImport), or create the intent with its contract (createClusterIntent)"
)
