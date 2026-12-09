package sandboxbroker

// Minimal fixture mirroring the policy markers asserted by `aitown security audit --static`.
type Policy struct {
	Runtime string
}

type MountSpec struct {
	Subpath  string
	ReadOnly bool
}

func DefaultPolicy() Policy {
	return Policy{
		Runtime: "runsc",
	}
}

func (p Policy) ValidateAndBuild(taskID string) []MountSpec {
	return []MountSpec{
		{Subpath: taskID},
		{ReadOnly: true},
	}
}
