package core

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
)

// The executable inventory of these three SDK modules is exactly main.dang.
// The built-in SDK evaluates the top-level .dang files in SourceSubpath and
// looks for dang.toml up to SourceRootSubpath. For the pins the two paths
// are equal, no config exists, and the programs do not import other sources.
// Check the *effective* SDK context, not just the repository's pin metadata.
func checkpointCheckDangInventory(mountRoot, subpath string) error {
	root := filepath.Join(mountRoot, subpath)
	st, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("invalid Dang source directory")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	var manifest, program bool
	for _, e := range entries {
		name := e.Name()
		switch {
		case name == "main.dang", name == "dagger-module.toml":
			info, err := e.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() || info.Mode().Perm()&0111 != 0 {
				return fmt.Errorf("unexpected mode on %s", name)
			}
			if name == "main.dang" {
				program = true
			} else {
				manifest = true
			}
		case strings.HasSuffix(name, ".dang") || name == "dang.toml" || e.Type()&os.ModeSymlink != 0:
			return fmt.Errorf("unexpected Dang source entry %q", name)
		}
	}
	if !manifest || !program {
		return fmt.Errorf("incomplete Dang executable inventory")
	}
	return nil
}

// This is intentionally not Directory.asModuleSource: ordinary source
// discovery loads defaults from the caller's host. All three verified
// manifests have exactly the indicated SDK, engine version and no options.
// Construct only those settings; there is no caller workspace or host
// default-path source. The caller installs the trusted builtin SDK adapter.
func checkpointInertDangSource(p checkpointDangPin, data *checkpointDangModule, dir dagql.ObjectResult[*Directory]) (*ModuleSource, error) {
	const version = "v1.0.0-0"
	url := "https://" + p.repo
	git := &GitModuleSource{CloneRef: data.Clone, ResolvedCloneRef: url, HTMLRepoURL: url, RepoRootPath: p.repo, Symbolic: data.symbolic(p), Version: data.Version, Commit: p.commit, Ref: data.Ref, Selector: data.Selector, UnfilteredContextDir: dir}
	link, err := git.Link(p.root, -1, -1)
	if err != nil {
		return nil, err
	}
	git.HTMLURL = link
	return &ModuleSource{ConfigExists: true, ConfigFilename: "dagger-module.toml", ModuleName: data.Name, ModuleOriginalName: data.Name, EngineVersion: version, ConfigEngineVersion: version, SDK: &SDKConfig{Source: "dang"}, Kind: ModuleSourceKindGit, Git: git, SourceRootSubpath: p.root, SourceSubpath: p.root, OriginalSubpath: p.root, ContextDirectory: dir, UserDefaults: NewEnvFile(false), DisableDefaultFunctionCaching: !engine.CheckVersionCompatibility(engine.BaseVersion(version), engine.MinimumDefaultFunctionCachingModuleVersion)}, nil
}
