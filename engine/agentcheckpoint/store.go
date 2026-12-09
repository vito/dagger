// Package agentcheckpoint stores opaque manifests and their content-addressed
// inputs on a private local filesystem. Callers must exclude secret material.
package agentcheckpoint

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"
	"time"

	"github.com/gofrs/flock"
	"github.com/opencontainers/go-digest"
)

var (
	ErrConflict = errors.New("checkpoint head changed")
	ErrCorrupt  = errors.New("corrupt checkpoint")
	// ErrCorruptHead means Commit could not validate the existing head,
	// not that it rejected the caller's proposed next revision.
	ErrCorruptHead = errors.New("corrupt checkpoint head")
	// ErrIndeterminate means the head may have changed, but publication could
	// not be confirmed. Reconcile the head before retrying. No receipt was issued.
	ErrIndeterminate = errors.New("checkpoint publication indeterminate")
	validName        = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
)

// BlobReader is all a decoder needs from the immutable store.
type BlobReader interface {
	OpenBlob(context.Context, digest.Digest) (io.ReadCloser, error)
}

// VerifyManifest opens every blob required by the manifest's trusted format.
// The reader checks membership before touching disk and hashes the same file
// it returns. The store also checks that no declared blobs went unopened.
// The verifier must make reads synchronously and must not retain the reader.
type VerifyManifest func(context.Context, []byte, BlobReader) error

type Store struct {
	base   string
	verify VerifyManifest
}

// WithVerifier returns a store whose Commit and Load enforce the given format.
func (s *Store) WithVerifier(verify VerifyManifest) *Store {
	return &Store{base: s.base, verify: verify}
}

type scopedBlobs struct {
	store   *Store
	allowed map[digest.Digest]bool
}

func (r scopedBlobs) OpenBlob(ctx context.Context, d digest.Digest) (io.ReadCloser, error) {
	if _, ok := r.allowed[d]; !ok {
		return nil, fmt.Errorf("%w: blob %s not in receipt", ErrCorrupt, d)
	}
	return r.store.OpenBlob(ctx, d)
}

type verifyingBlobs struct{ scopedBlobs }

func (r verifyingBlobs) OpenBlob(ctx context.Context, d digest.Digest) (io.ReadCloser, error) {
	f, err := r.scopedBlobs.OpenBlob(ctx, d)
	if err == nil {
		r.allowed[d] = true
	}
	return f, err
}

// Open creates a 0700 store under an existing trusted parent. An existing
// store must already be private. The filesystem must support hard links,
// atomic rename, advisory file locks and directory fsync. Store processes
// must be the only writers; garbage collection is deliberately not performed.
func Open(baseDir string) (*Store, error) {
	if baseDir == "" {
		return nil, errors.New("empty checkpoint directory")
	}
	base, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, err
	}
	for _, dir := range []string{base, filepath.Join(base, "blobs"), filepath.Join(base, "revisions"), filepath.Join(base, "heads")} {
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
			return nil, fmt.Errorf("not a private checkpoint directory: %s", dir)
		}
	}
	// Sync even on EEXIST: another Open might have just created the entry.
	if err := syncDir(base); err != nil {
		return nil, err
	}
	if err := syncDir(filepath.Dir(base)); err != nil {
		return nil, err
	}
	return &Store{base: base}, nil
}

// ListNames lists published heads by publication time (newest first), not
// revisions or staged writes. It is a discovery operation: LoadScoped still
// verifies the chosen head and its complete input closure before restore.
func (s *Store) ListNames(ctx context.Context) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.base, "heads"))
	if err != nil {
		return nil, err
	}
	type head struct {
		name  string
		mtime time.Time
	}
	heads := make([]head, 0, len(entries))
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !validName.MatchString(e.Name()) { // in particular, skip .pending-* files
			continue
		}
		info, err := e.Info()
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return nil, fmt.Errorf("%w: not a private regular head: %s", ErrCorrupt, e.Name())
		}
		heads = append(heads, head{e.Name(), info.ModTime()})
	}
	// ReadDir supplies name order for ties.
	slices.SortStableFunc(heads, func(a, b head) int { return b.mtime.Compare(a.mtime) })
	names := make([]string, len(heads))
	for i, h := range heads {
		names[i] = h.name
	}
	return names, nil
}

func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func validDigest(d digest.Digest) bool {
	return d.Validate() == nil && d.Algorithm() == digest.SHA256
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func openPrivate(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("%w: not a private regular file: %s", ErrCorrupt, path)
	}
	return os.Open(path)
}

// verified opens, hashes and rewinds the same descriptor. Immutable store
// files are never modified or replaced, including on deduplication hits.
func verified(ctx context.Context, dir string, d digest.Digest) (*os.File, error) {
	if !validDigest(d) {
		return nil, errors.New("invalid checkpoint digest")
	}
	f, err := openPrivate(filepath.Join(dir, d.Encoded()))
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	if _, err = io.Copy(h, contextReader{ctx, f}); err == nil && digest.NewDigest(digest.SHA256, h) != d {
		err = fmt.Errorf("%w: digest mismatch for %s", ErrCorrupt, d)
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// stage writes and syncs an unpublished temporary file. Caller removes it.
func stage(ctx context.Context, dir string, r io.Reader) (string, digest.Digest, error) {
	f, err := os.CreateTemp(dir, ".pending-")
	if err != nil {
		return "", "", err
	}
	h := sha256.New()
	if _, err = io.Copy(io.MultiWriter(f, h), contextReader{ctx, r}); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", "", err
	}
	return f.Name(), digest.NewDigest(digest.SHA256, h), nil
}

func put(ctx context.Context, dir string, r io.Reader) (digest.Digest, error) {
	tmp, d, err := stage(ctx, dir, r)
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	if err := os.Link(tmp, filepath.Join(dir, d.Encoded())); errors.Is(err, os.ErrExist) {
		f, err := verified(ctx, dir, d)
		if err != nil {
			return "", err
		}
		f.Close()
	} else if err != nil {
		return "", err
	}
	if err := syncDir(dir); err != nil {
		return "", err
	}
	return d, nil
}

func (s *Store) PutBlob(ctx context.Context, r io.Reader) (digest.Digest, error) {
	return put(ctx, filepath.Join(s.base, "blobs"), r)
}

func (s *Store) OpenBlob(ctx context.Context, d digest.Digest) (io.ReadCloser, error) {
	f, err := verified(ctx, filepath.Join(s.base, "blobs"), d)
	if err != nil {
		return nil, err
	}
	return f, nil
}

type revision struct {
	Version  int             `json:"version"`
	Name     string          `json:"name"`
	Previous digest.Digest   `json:"previous,omitempty"`
	Required []digest.Digest `json:"required,omitempty"`
	Manifest []byte          `json:"manifest"`
}

func (s *Store) verifyRequired(ctx context.Context, manifest []byte, required []digest.Digest) (BlobReader, error) {
	r := scopedBlobs{s, make(map[digest.Digest]bool, len(required))}
	for _, d := range required {
		if !validDigest(d) {
			return nil, fmt.Errorf("%w: invalid required digest", ErrCorrupt)
		}
		r.allowed[d] = false
	}
	if s.verify != nil {
		// A codec may use its input as scratch. It must not modify the
		// receipt bytes published by Commit/Import or returned by Load.
		if err := s.verify(ctx, bytes.Clone(manifest), verifyingBlobs{r}); err != nil {
			return nil, err
		}
		for d, seen := range r.allowed {
			if !seen {
				return nil, fmt.Errorf("%w: unreferenced required blob %s", ErrCorrupt, d)
			}
		}
	} else {
		for _, d := range required {
			f, err := r.OpenBlob(ctx, d)
			if err != nil {
				return nil, fmt.Errorf("required blob: %w", err)
			}
			if err := f.Close(); err != nil {
				return nil, err
			}
		}
	}
	return r, nil
}

// Commit replaces a named head iff its revision is expectedPrevious (empty
// for create only). The returned revision is a receipt for the entire set of
// required blobs, immutable revision, and head. No receipt is issued on error.
func (s *Store) Commit(ctx context.Context, name string, expectedPrevious digest.Digest, manifest []byte, required []digest.Digest) (digest.Digest, error) {
	return s.commit(ctx, name, expectedPrevious, manifest, required, os.Rename)
}

// ImportRevision installs an already-issued receipt under an absent local
// head. expectedID is the independently selected receipt, not a digest learned
// from body. Stage its required blobs first. Previous describes the source's
// history; it is not an input to decoding this revision, and is not rewritten
// to the local head. Import never replaces an existing head.
func (s *Store) ImportRevision(ctx context.Context, name string, expectedID digest.Digest, body []byte) (digest.Digest, error) {
	if s.verify == nil {
		return "", errors.New("import requires a manifest verifier")
	}
	if !validDigest(expectedID) || digest.FromBytes(body) != expectedID {
		return "", fmt.Errorf("%w: imported revision digest mismatch", ErrCorrupt)
	}
	r, err := decodeRevision(name, body)
	if err != nil {
		return "", err
	}
	// Accept only the canonical envelope our Commit emits. In particular,
	// don't silently normalize a different envelope into a different receipt.
	canonical, err := json.Marshal(r)
	if err != nil || !bytes.Equal(body, canonical) || !slices.IsSorted(r.Required) || len(slices.Compact(slices.Clone(r.Required))) != len(r.Required) {
		return "", fmt.Errorf("%w: noncanonical import", ErrCorrupt)
	}
	return s.publish(ctx, "", *r, os.Rename)
}

func (s *Store) commit(ctx context.Context, name string, expected digest.Digest, manifest []byte, required []digest.Digest, rename func(string, string) error) (digest.Digest, error) {
	required = slices.Clone(required)
	slices.Sort(required)
	return s.publish(ctx, expected, revision{1, name, expected, slices.Compact(required), manifest}, rename)
}

// expected is the required local head; r.Previous is part of the immutable
// source receipt. They differ only when bootstrapping from an imported cut.
func (s *Store) publish(ctx context.Context, expected digest.Digest, r revision, rename func(string, string) error) (digest.Digest, error) {
	name := r.Name
	if !validName.MatchString(name) {
		return "", errors.New("invalid checkpoint name")
	}
	if expected != "" && !validDigest(expected) {
		return "", errors.New("invalid expected revision")
	}
	lock := flock.New(filepath.Join(s.base, "write.lock"), flock.SetPermissions(0600))
	ok, err := lock.TryLockContext(ctx, 10*time.Millisecond)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errors.New("checkpoint lock not acquired")
	}
	defer lock.Unlock()
	prev, _, err := s.Load(ctx, name)
	if errors.Is(err, ErrCorrupt) {
		return "", fmt.Errorf("%w: %w", ErrCorruptHead, err)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if prev != expected {
		return "", ErrConflict
	}
	if _, err := s.verifyRequired(ctx, r.Manifest, r.Required); err != nil {
		return "", err
	}
	// PutBlob may have linked a verified blob and not yet synced its directory.
	if err := syncDir(filepath.Join(s.base, "blobs")); err != nil {
		return "", err
	}
	body, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	rev, err := put(ctx, filepath.Join(s.base, "revisions"), bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	heads := filepath.Join(s.base, "heads")
	tmp, _, err := stage(ctx, heads, bytes.NewBufferString(rev.String()))
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := rename(tmp, filepath.Join(heads, name)); err != nil {
		// POSIX doesn't guarantee that the destination is unchanged on EIO.
		if errors.Is(err, syscall.EIO) {
			return "", fmt.Errorf("%w: %w", ErrIndeterminate, err)
		}
		return "", err
	}
	if err := syncDir(heads); err != nil {
		return "", fmt.Errorf("%w: %w", ErrIndeterminate, err)
	}
	return rev, nil
}

// Load verifies the current immutable revision and its required blobs before
// returning the manifest. Only an absent head returns os.ErrNotExist.
func (s *Store) Load(ctx context.Context, name string) (digest.Digest, []byte, error) {
	id, manifest, _, err := s.LoadScoped(ctx, name)
	return id, manifest, err
}

// LoadScoped returns a reader limited to this exact revision even if the
// named head moves. Decoders must not use the ambient Store to open inputs.
func (s *Store) LoadScoped(ctx context.Context, name string) (digest.Digest, []byte, BlobReader, error) {
	id, err := s.headID(ctx, name)
	if err != nil {
		return "", nil, nil, err
	}
	return s.LoadRevisionScoped(ctx, name, id)
}

func (s *Store) headID(ctx context.Context, name string) (digest.Digest, error) {
	if !validName.MatchString(name) {
		return "", errors.New("invalid checkpoint name")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f, err := openPrivate(filepath.Join(s.base, "heads", name))
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 72)) // 71-byte canonical SHA-256 digest; reject trailing bytes.
	if err != nil {
		return "", err
	}
	d := digest.Digest(b)
	if !validDigest(d) {
		return "", fmt.Errorf("%w: malformed checkpoint head", ErrCorrupt)
	}
	return d, nil
}

// LoadRevisionScoped verifies an immutable receipt, including its name and
// required blobs, without resolving (or modifying) the current head.
func (s *Store) LoadRevisionScoped(ctx context.Context, name string, d digest.Digest) (digest.Digest, []byte, BlobReader, error) {
	if !validName.MatchString(name) || !validDigest(d) {
		return "", nil, nil, errors.New("invalid checkpoint name or revision")
	}
	r, err := openPrivate(filepath.Join(s.base, "revisions", d.Encoded()))
	if err != nil {
		return "", nil, nil, loadError(err)
	}
	defer r.Close()
	body, err := io.ReadAll(contextReader{ctx, r})
	if err != nil {
		return "", nil, nil, err
	}
	if digest.FromBytes(body) != d {
		return "", nil, nil, fmt.Errorf("%w: revision digest mismatch", ErrCorrupt)
	}
	rev, err := decodeRevision(name, body)
	if err != nil {
		return "", nil, nil, err
	}
	blobs, err := s.verifyRequired(ctx, rev.Manifest, rev.Required)
	if err != nil {
		return "", nil, nil, loadError(err)
	}
	return d, rev.Manifest, blobs, nil
}

func decodeRevision(name string, body []byte) (*revision, error) {
	var rev revision
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rev); err != nil {
		return nil, fmt.Errorf("%w: invalid revision", ErrCorrupt)
	}
	if err := dec.Decode(new(any)); err != io.EOF || rev.Version != 1 || rev.Name != name || (rev.Previous != "" && !validDigest(rev.Previous)) {
		return nil, fmt.Errorf("%w: invalid revision metadata", ErrCorrupt)
	}
	return &rev, nil
}

func loadError(err error) error {
	// An incomplete head is not an absent head, especially for create-only CAS.
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	return err
}
