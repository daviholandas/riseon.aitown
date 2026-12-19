package sandboxbroker

// Minimal fixture mirroring the housekeeper container payload asserted by `aitown security audit --static`.
func housekeeperPayload(spec HousekeeperSpec, extraHosts []string) map[string]any {
	hostConfig := map[string]any{
		"Runtime":        spec.Runtime,
		"NetworkMode":    spec.Network,
		"CapDrop":        []string{"ALL"},
		"SecurityOpt":    []string{"no-new-privileges:true"},
		"ReadonlyRootfs": true,
		"Privileged":     false,
		"Tmpfs":          spec.Tmpfs,
	}
	return map[string]any{
		"Image":      spec.Image,
		"User":       "1000:1000",
		"HostConfig": hostConfig,
	}
}
