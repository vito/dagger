package git

import (
	"bufio"
	"context"
	"crypto/sha1" // Git SHA-1 object identity, not a security primitive
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
)

// Compare the selected module/config paths directly to HEAD, not to the
// host index. Assume-unchanged, skip-worktree, ignored files and clean
// filters must not hide different executable bytes. Don't invoke filters or
// read the contents of any added or unrelated file. Only a bit crosses the
// attachable boundary. Unsupported file types and symlinks fail closed.
func checkpointInputsClean(ctx context.Context, checkout, sha string, paths []string) (bool, error) {
	if len(paths) == 0 || len(paths) > 1024 || len(sha) != 40 {
		return false, errors.New("invalid checkpoint input selection")
	}
	wanted := map[string]bool{}
	for _, p := range paths {
		if !fs.ValidPath(p) || strings.ContainsAny(p, "\\\x00") || slices.Contains(strings.Split(strings.ToLower(p), "/"), ".git") {
			return false, errors.New("invalid checkpoint input path")
		}
		wanted[p] = true
	}
	selected := func(p string) bool {
		for ; ; p = path.Dir(p) {
			if wanted[p] {
				return true
			}
			if p == "." {
				return false
			}
		}
	}
	ancestors := map[string]bool{}
	for p := range wanted {
		for a := path.Dir(p); a != "."; a = path.Dir(a) {
			ancestors[a] = true
		}
		if p != "." && selected(path.Dir(p)) {
			delete(wanted, p)
		}
	}
	type blob struct{ mode, sha string }
	blobs := map[string]blob{}
	// Stream the tree inventory: paths above the selection can themselves be
	// symlinks or submodules. Git does not follow them and neither may we.
	cmd := hostGitCommand(ctx, checkout, []string{"GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1"}, "ls-tree", "-r", "-z", sha)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return false, err
	}
	if err = cmd.Start(); err != nil {
		return false, err
	}
	scan := bufio.NewReader(pipe)
	clean := true
	for {
		row, e := scan.ReadString(0)
		if e == io.EOF {
			break
		}
		if e != nil {
			clean = false
			break
		}
		hdr, p, ok := strings.Cut(strings.TrimSuffix(row, "\x00"), "\t")
		if !ok {
			clean = false
			break
		}
		if ancestors[p] {
			clean = false
			break
		}
		if !selected(p) {
			continue
		}
		parts := strings.Fields(hdr)
		if len(parts) != 3 || parts[1] != "blob" || (parts[0] != "100644" && parts[0] != "100755") {
			clean = false
			break
		}
		blobs[p] = blob{parts[0], parts[2]}
	}
	pipe.Close()
	err = cmd.Wait()
	if !clean {
		return false, nil
	}
	if err != nil {
		return false, errors.New("cannot inspect checkpoint input tree")
	}
	// A changed ignore rule can hide a previously visible tracked module
	// from working-tree discovery. Refuse that case, not every ignore edit.
	if len(blobs) != 0 {
		var names strings.Builder
		for p := range blobs {
			names.WriteString(p)
			names.WriteByte(0)
		}
		cmd := hostGitCommand(ctx, checkout, nil, "check-ignore", "--no-index", "--stdin", "-z")
		cmd.Stdin = strings.NewReader(names.String())
		err := cmd.Run()
		var exit *exec.ExitError
		if err == nil {
			return false, nil
		}
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return false, errors.New("cannot verify checkpoint input visibility")
		}
	}
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return false, err
	}
	defer root.Close()
	for a := range ancestors {
		st, e := root.Lstat(a)
		if errors.Is(e, fs.ErrNotExist) {
			continue
		}
		if e != nil || !st.IsDir() {
			return false, nil
		}
	}
	mismatch := errors.New("different input")
	for p := range wanted {
		if st, e := root.Lstat(p); errors.Is(e, fs.ErrNotExist) {
			continue
		} else if e != nil {
			return false, e
		} else if st.Mode()&fs.ModeSymlink != 0 {
			return false, nil
		}
		err = fs.WalkDir(root.FS(), p, func(name string, entry fs.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if e := ctx.Err(); e != nil {
				return e
			}
			if name == ".git" {
				if entry.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if entry.IsDir() {
				return nil
			}
			b, ok := blobs[name]
			if !ok || !entry.Type().IsRegular() {
				return mismatch
			}
			info, e := entry.Info()
			if e != nil {
				return e
			}
			if (info.Mode()&0100 != 0) != (b.mode == "100755") {
				return mismatch
			}
			f, e := root.Open(name)
			if e != nil {
				return e
			}
			defer f.Close()
			current, e := f.Stat()
			if e != nil {
				return e
			}
			if !current.Mode().IsRegular() || !os.SameFile(info, current) {
				return mismatch
			}
			h := sha1.New()
			fmt.Fprintf(h, "blob %d\x00", info.Size())
			n, e := io.Copy(h, io.LimitReader(f, info.Size()+1))
			if e != nil {
				return e
			}
			if n != info.Size() || fmt.Sprintf("%x", h.Sum(nil)) != b.sha {
				return mismatch
			}
			delete(blobs, name)
			return nil
		})
		if errors.Is(err, mismatch) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	return len(blobs) == 0, nil
}
