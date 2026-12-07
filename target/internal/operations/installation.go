package operations

import "context"

// Installation is the allowlisted deployment metadata. Schema is shown only
// by the operator command.
type Installation struct {
	Revision         string
	Modified         string
	GoVersion        string
	DriverVersion    string
	ServerVersion    string
	MigrationVersion string
	Schema           string
}

// Installation reads the build, runtime and database facts.
func (d Deployment) Installation(ctx context.Context) Installation {
	return Installation{}
}
