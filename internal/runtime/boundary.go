package runtime

import (
	"errors"
	"os"
	"path/filepath"
)

// AVMHomeDir resolves the root of AVM-managed state. Runtime drivers use
// this instead of importing infra/home so the runtime and infrastructure
// layers remain siblings.
func AVMHomeDir() (string, error) {
	if root := os.Getenv("AVM_HOME"); root != "" {
		return root, nil
	}
	hd, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if hd == "" {
		return "", errors.New("runtime: empty user home dir")
	}
	return filepath.Join(hd, ".avm"), nil
}

// BoundaryStateDir returns the target AVM Agent x runtime isolation root.
//
// The Agent/Profile is the primary object, so the durable layout groups
// runtime-specific projections under the Agent:
//
//	$AVM_HOME/boundaries/<agent-name>/<runtime-name>
func BoundaryStateDir(runtimeName, agentName string) (string, error) {
	root, err := AVMHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "boundaries", agentName, runtimeName), nil
}

// ProfileSharedSkillsDir returns the Agent/Profile-level shared skill
// root. Runtime-specific boundaries project this directory into their
// native loaders, but the profile owns the cross-runtime skill set.
func ProfileSharedSkillsDir(agentName string) (string, error) {
	root, err := AVMHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "boundaries", agentName, "shared", "skills"), nil
}

// LegacyBoundaryStateDir returns the pre-reorder boundary path used by
// older AVM builds. It is kept only for one-way compatibility migration.
func LegacyBoundaryStateDir(runtimeName, agentName string) (string, error) {
	root, err := AVMHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "boundaries", runtimeName, agentName), nil
}
