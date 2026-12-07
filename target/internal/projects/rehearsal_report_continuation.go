package projects

// ReportChoice is an eligible reporting scope in the current Projects projection.
// A blank TopLevelID means the actor cannot establish visible ancestry to a root.
type ReportChoice struct {
	Project
	TopLevelID string
	Leaf       bool
}
