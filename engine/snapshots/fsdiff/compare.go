package fsdiff

type Comparison uint8

const (
	CompareCompat Comparison = iota
	CompareContentOnMetadataMatch
	// CompareInodeThenContent treats files backed by the same inode as
	// unchanged and compares content whenever distinct files have otherwise
	// matching metadata. Snapshots of a shared lineage resolve unchanged
	// files to the same backing inode even across separate mounts, so this
	// stays O(changed files) there while still catching files whose stat
	// happens to collide (same size and mtime, different bytes).
	CompareInodeThenContent
	// CompareInodeOnly is a conservative, content-free variant for bounded
	// inspections. Distinct backing files always count as potentially changed,
	// even if all their metadata matches.
	CompareInodeOnly
	// CompareArchive preserves directory mtimes and rewrites multiply-linked
	// files, even on a content/metadata match, to encode their link groups.
	CompareArchive
	// CompareGitTree verifies checkout ownership, types, contents, symlink
	// targets and modes, allowing only local/remote checkout umask pairs.
	// Timestamps aren't Git history.
	CompareGitTree
	// CompareCheckoutContent compares Git-checkout paths by their contents,
	// ownership and exact modes. Snapshotter mtimes and external hardlinks
	// are not project edits.
	CompareCheckoutContent
)
