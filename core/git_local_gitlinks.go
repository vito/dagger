package core

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	fscopy "github.com/dagger/dagger/internal/fsutil/copy"
	"github.com/dagger/dagger/util/gitutil"
)

// A source-only checkout has no .git directories. Also remove pointer
// files whose targets are inside the superproject database being removed;
// they are Git-generated metadata, not versioned submodule content.
func discardCheckoutGitDir(root, gitDir string) error {
	if _, err := os.Stat(filepath.Join(gitDir, "modules")); err == nil {
		if err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if e.Name() != ".git" {
				return nil
			}
			if e.IsDir() {
				return filepath.SkipDir
			}
			parent := filepath.Dir(p)
			info, err := os.Stat(parent)
			if err != nil {
				return err
			}
			if err = os.Remove(p); err != nil {
				return err
			}
			return os.Chtimes(parent, info.ModTime(), info.ModTime())
		}); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.RemoveAll(gitDir)
}

// Select gitlinks by the object database, not by .gitmodules (which supplies
// URLs and can disagree with the committed tree). Preserve arbitrary path
// bytes, including tabs and newlines, with ls-tree's NUL-delimited form.
func pinnedGitlinks(ctx context.Context, git *gitutil.GitCLI, sha string) (map[string]string, error) {
	if !IsFullGitSHA(sha) {
		return nil, errors.New("invalid gitlink base commit")
	}
	out, err := git.Run(ctx, "ls-tree", "-rz", sha)
	if err != nil {
		return nil, err
	}
	links := map[string]string{}
	for entry := range strings.SplitSeq(string(out), "\x00") {
		if !strings.HasPrefix(entry, "160000 ") {
			continue
		}
		header, path, ok := strings.Cut(entry, "\t")
		id, valid := strings.CutPrefix(header, "160000 commit ")
		if !ok || !valid || !IsFullGitSHA(id) || !fs.ValidPath(path) || path == "." || workspaceTarGitPath(path) {
			return nil, errors.New("invalid pinned gitlink")
		}
		links[path] = id
	}
	return links, nil
}

func copyPinnedGitlinks(ctx context.Context, source *gitutil.GitCLI, pin, target, tree, dest string) error {
	current, err := pinnedGitlinks(ctx, source, target)
	if err != nil || len(current) == 0 {
		return err
	}
	known := current
	if target != pin {
		known, err = pinnedGitlinks(ctx, source, pin)
		if err != nil {
			return err
		}
		// .gitmodules can change which gitlinks Git actually populates
		// (e.g. update=none), independently of their object IDs.
		diff, err := source.Run(ctx, "diff-tree", "--no-renames", "--name-only", "--no-commit-id", pin, target, "--", ".gitmodules")
		if err != nil {
			return err
		}
		if len(diff) != 0 {
			return errors.New("checkpoint does not contain the selected submodule configuration")
		}
	}
	for p, id := range current {
		if known[p] != id {
			return fmt.Errorf("checkpoint does not contain gitlink %q at %s", p, id)
		}
		from, err := checkpointSelectedPath(tree, p)
		if err != nil {
			return err
		}
		to, err := checkpointSelectedPath(dest, p)
		if err != nil {
			return err
		}
		for _, d := range []string{from, to} {
			st, err := os.Lstat(d)
			if err != nil {
				return err
			}
			if !st.IsDir() {
				return fmt.Errorf("gitlink %q is not a directory", p)
			}
		}
		if err := fscopy.Copy(ctx, from, "/", to, "/", fscopy.WithCopyInfo(fscopy.CopyInfo{CopyDirContents: true})); err != nil {
			return err
		}
		// CopyDirContents doesn't replace the git-created mount directory;
		// a remote checkout and local checkout can have different umasks.
		info, err := os.Stat(from)
		if err != nil {
			return err
		}
		if err := os.Chmod(to, info.Mode()); err != nil {
			return err
		}
	}
	return nil
}
