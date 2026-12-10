package nuget

// NotRestoredError reports a project whose restored package graph could
// not be read: its project.assets.json is missing, because the project was
// never restored, or its restore is out of date. Problems is guget's
// explanation, naming the project and the cause.
type NotRestoredError struct {
	Problems string
}

func (e *NotRestoredError) Error() string { return e.Problems }
