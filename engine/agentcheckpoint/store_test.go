package agentcheckpoint

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "store"))
	require.NoError(t, err)
	return s
}
func putBlob(t *testing.T, s *Store, data string) digest.Digest {
	t.Helper()
	d, err := s.PutBlob(t.Context(), strings.NewReader(data))
	require.NoError(t, err)
	require.Equal(t, digest.FromString(data), d)
	return d
}
func commit(t *testing.T, s *Store, prev digest.Digest, manifest string, required ...digest.Digest) digest.Digest {
	t.Helper()
	d, err := s.Commit(t.Context(), "label", prev, []byte(manifest), required)
	require.NoError(t, err)
	require.NotEmpty(t, d)
	return d
}
func assertLoad(t *testing.T, s *Store, rev digest.Digest, want string) {
	t.Helper()
	d, body, err := s.Load(t.Context(), "label")
	require.NoError(t, err)
	require.Equal(t, rev, d)
	require.Equal(t, []byte(want), body)
}

func TestListPublishedHeads(t *testing.T) {
	s := newStore(t)
	heads := filepath.Join(s.base, "heads")
	for _, name := range []string{"a", "b"} {
		_, err := s.Commit(t.Context(), name, "", []byte("cut"), nil)
		require.NoError(t, err)
	}
	old := time.Unix(100, 0)
	require.NoError(t, os.Chtimes(filepath.Join(heads, "a"), old, old))
	require.NoError(t, os.WriteFile(filepath.Join(heads, ".pending-123"), []byte("unpublished"), 0600))
	names, err := s.ListNames(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{"b", "a"}, names)
	require.NoError(t, os.Symlink("a", filepath.Join(heads, "link")))
	_, err = s.ListNames(t.Context())
	require.ErrorIs(t, err, ErrCorrupt)
}

func TestRoundTrip(t *testing.T) {
	s := newStore(t)
	d := putBlob(t, s, "payload")
	require.Equal(t, d, putBlob(t, s, "payload"))
	first := commit(t, s, "", "first", d, d)
	receipt, err := s.Commit(t.Context(), "label", first, []byte("bad"), []digest.Digest{digest.FromString("absent")})
	require.Error(t, err)
	require.Empty(t, receipt)
	assertLoad(t, s, first, "first")
	next := commit(t, s, first, "second\x00\xff", d)
	require.NotEqual(t, first, next)
	reopened, err := Open(s.base)
	require.NoError(t, err)
	assertLoad(t, reopened, next, "second\x00\xff")
	r, err := reopened.OpenBlob(t.Context(), d)
	require.NoError(t, err)
	defer r.Close()
	b, err := io.ReadAll(r)
	require.NoError(t, err)
	require.Equal(t, "payload", string(b))
	_, err = os.Stat(filepath.Join(s.base, "revisions", first.Encoded()))
	require.NoError(t, err)
	require.NoError(t, filepath.WalkDir(s.base, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		require.Zero(t, info.Mode().Perm()&0077, path)
		return nil
	}))
}

func TestLoadRevisionAfterHeadAdvance(t *testing.T) {
	s := newStore(t)
	oldBlob := putBlob(t, s, "old blob")
	approved := commit(t, s, "", "approved cut", oldBlob)
	newBlob := putBlob(t, s, "new blob")
	latest := commit(t, s, approved, "newer cut", newBlob)

	got, manifest, blobs, err := s.LoadRevisionScoped(t.Context(), "label", approved)
	require.NoError(t, err)
	require.Equal(t, approved, got)
	require.Equal(t, "approved cut", string(manifest))
	_, err = blobs.OpenBlob(t.Context(), newBlob)
	require.ErrorIs(t, err, ErrCorrupt)
	_, _, _, err = s.LoadRevisionScoped(t.Context(), "other", approved)
	require.ErrorIs(t, err, ErrCorrupt, "receipt must belong to the named trace")
	require.NoError(t, os.Remove(filepath.Join(s.base, "blobs", oldBlob.Encoded())))
	_, _, _, err = s.LoadRevisionScoped(t.Context(), "label", approved)
	require.ErrorIs(t, err, ErrCorrupt, "verify historical inputs; never fall back")
	assertLoad(t, s, latest, "newer cut")
}

func TestImportRevisionWithoutHistory(t *testing.T) {
	ctx := t.Context()
	source := newStore(t)
	parent := commit(t, source, "", "old", putBlob(t, source, "old only"))
	blob := putBlob(t, source, "current data")
	id := commit(t, source, parent, string(blob), blob)
	body, err := os.ReadFile(filepath.Join(source.base, "revisions", id.Encoded()))
	require.NoError(t, err)

	opaque := newStore(t)
	putBlob(t, opaque, "current data")
	_, err = opaque.ImportRevision(ctx, "label", id, body)
	require.Error(t, err, "an opaque store cannot attest this receipt")
	_, _, err = opaque.Load(ctx, "label")
	require.ErrorIs(t, err, os.ErrNotExist)
	dest := newStore(t).WithVerifier(func(ctx context.Context, manifest []byte, r BlobReader) error {
		f, err := r.OpenBlob(ctx, digest.Digest(manifest))
		clear(manifest) // simulate a decoder that uses its argument as scratch
		if err != nil {
			return err
		}
		return f.Close()
	})
	_, err = dest.ImportRevision(ctx, "label", id, body)
	require.Error(t, err, "missing input")
	_, _, err = dest.Load(ctx, "label")
	require.ErrorIs(t, err, os.ErrNotExist)
	require.Equal(t, blob, putBlob(t, dest, "current data"))
	_, err = dest.ImportRevision(ctx, "other", id, body)
	require.ErrorIs(t, err, ErrCorrupt)
	_, err = dest.ImportRevision(ctx, "label", parent, body)
	require.ErrorIs(t, err, ErrCorrupt)
	got, err := dest.ImportRevision(ctx, "label", id, body)
	require.NoError(t, err)
	require.Equal(t, id, got)
	assertLoad(t, dest, id, string(blob))
	_, err = os.Stat(filepath.Join(dest.base, "revisions", parent.Encoded()))
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = dest.ImportRevision(ctx, "label", id, body)
	require.ErrorIs(t, err, ErrConflict)
	// Ordinary CAS publication continues from the imported head, not its
	// absent predecessor.
	next := commit(t, dest, id, string(blob), blob)
	require.NotEqual(t, id, next)
}

func TestAmbiguousRename(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprint(changed), func(t *testing.T) {
			s := newStore(t)
			prev := commit(t, s, "", "first")
			receipt, err := s.commit(t.Context(), "label", prev, []byte("second"), nil, func(src, dst string) error {
				if changed {
					require.NoError(t, os.Rename(src, dst))
				}
				return syscall.EIO
			})
			require.Empty(t, receipt)
			require.ErrorIs(t, err, ErrIndeterminate)
			require.ErrorIs(t, err, syscall.EIO)
			_, manifest, err := s.Load(t.Context(), "label")
			require.NoError(t, err)
			if changed {
				require.Equal(t, "second", string(manifest))
			} else {
				require.Equal(t, "first", string(manifest))
			}
		})
	}
}

func TestCASWriters(t *testing.T) {
	s := newStore(t)
	prev := commit(t, s, "", "first")
	const n = 8
	start := make(chan struct{})
	results := make(chan error, n)
	for i := range n {
		other, err := Open(s.base)
		require.NoError(t, err)
		go func() {
			<-start
			_, err := other.Commit(t.Context(), "label", prev, []byte(fmt.Sprint(i)), nil)
			results <- err
		}()
	}
	close(start)
	wins := 0
	for range n {
		err := <-results
		if err == nil {
			wins++
		} else {
			require.ErrorIs(t, err, ErrConflict)
		}
	}
	require.Equal(t, 1, wins)
}

func TestInvalidInputs(t *testing.T) {
	s := newStore(t)
	for _, name := range []string{"", "../foo", ".pending-head", "a/b", strings.Repeat("x", 129)} {
		_, err := s.Commit(t.Context(), name, "", nil, nil)
		require.Error(t, err)
		_, _, err = s.Load(t.Context(), name)
		require.Error(t, err)
	}
	for _, d := range []digest.Digest{"sha256:../../../etc/passwd", "xxh3:1234567890", ""} {
		_, err := s.OpenBlob(t.Context(), d)
		require.Error(t, err)
		_, err = s.Commit(t.Context(), "label", "", nil, []digest.Digest{d})
		require.Error(t, err)
	}
	_, _, err := s.Load(t.Context(), "label")
	require.ErrorIs(t, err, os.ErrNotExist)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = s.PutBlob(ctx, strings.NewReader(""))
	require.ErrorIs(t, err, context.Canceled)
}

func TestCorruptionIsNotAbsence(t *testing.T) {
	for _, part := range []string{"head", "revision", "blob", "missing revision", "missing blob", "symlink"} {
		t.Run(part, func(t *testing.T) {
			s := newStore(t)
			b := putBlob(t, s, "payload")
			d := commit(t, s, "", "first", b)
			path := filepath.Join(s.base, "heads", "label")
			switch part {
			case "revision", "missing revision":
				path = filepath.Join(s.base, "revisions", d.Encoded())
			case "blob", "missing blob", "symlink":
				path = filepath.Join(s.base, "blobs", b.Encoded())
			}
			switch {
			case strings.HasPrefix(part, "missing"):
				require.NoError(t, os.Remove(path))
			case part == "symlink":
				require.NoError(t, os.Rename(path, path+".moved"))
				require.NoError(t, os.Symlink(path+".moved", path))
			default:
				require.NoError(t, os.WriteFile(path, []byte("damaged"), 0600))
			}
			_, _, err := s.Load(t.Context(), "label")
			require.ErrorIs(t, err, ErrCorrupt)
			require.NotErrorIs(t, err, os.ErrNotExist)
			_, err = s.Commit(t.Context(), "label", "", nil, nil)
			require.ErrorIs(t, err, ErrCorrupt)
			if part == "blob" {
				_, err = s.PutBlob(t.Context(), strings.NewReader("payload"))
				require.ErrorIs(t, err, ErrCorrupt)
			}
		})
	}
}

// A real subprocess is killed while holding the writer lock, after the second
// revision and staged head are synced, but before the atomic head switch.
// The subprocess's deferred cleanup does not run. This is process death, not
// a simulation of power loss after rename (which permits either complete head).
func TestKilledDuringPublication(t *testing.T) {
	const env = "CHECKPOINT_TEST_CHILD_STORE"
	if base := os.Getenv(env); base != "" {
		s, err := Open(base)
		require.NoError(t, err)
		prev, _, err := s.Load(t.Context(), "label")
		require.NoError(t, err)
		b := putBlob(t, s, "new payload")
		_, err = s.commit(t.Context(), "label", prev, []byte("new"), []digest.Digest{b}, func(src, dst string) error {
			fmt.Fprintln(os.Stdout, "ready-to-rename")
			// stdin stays open until the parent kills us. Never publish if the parent disappears.
			_, _ = io.Copy(io.Discard, os.Stdin)
			return errors.New("parent disappeared")
		})
		t.Fatalf("child survived: %v", err)
	}
	s := newStore(t)
	old := putBlob(t, s, "prior payload")
	prev := commit(t, s, "", "old", old)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestKilledDuringPublication$")
	cmd.Env = append(os.Environ(), env+"="+s.base)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	defer stdin.Close()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err, line)
	require.Equal(t, "ready-to-rename\n", line)
	// The child has compared the old head and must exclude other processes
	// until rename, even though the parent opened the store independently.
	waiting, stopWaiting := context.WithTimeout(ctx, 100*time.Millisecond)
	defer stopWaiting()
	_, err = s.Commit(waiting, "label", prev, []byte("contender"), nil)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NoError(t, cmd.Process.Kill())
	require.Error(t, cmd.Wait(), stderr.String())
	reopened, err := Open(s.base)
	require.NoError(t, err)
	assertLoad(t, reopened, prev, "old")
	entries, err := os.ReadDir(filepath.Join(s.base, "revisions"))
	require.NoError(t, err)
	require.Len(t, entries, 2)
	// Prove the abrupt exit also released the interprocess lock.
	commit(t, reopened, prev, "third", old)
}
