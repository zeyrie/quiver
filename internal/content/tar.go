package content

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"time"
)

// maxArchiveBytes bounds the total decompressed bytes ImportTarGz reads from the gzip stream. It allows the
// skill's files (MaxSkillSize) plus the tar headers of the most entries the archive may hold: 2*MaxFiles
// entries (files plus directories and skipped entries), up to 4096 bytes of header each.
const maxArchiveBytes = MaxSkillSize + 2*MaxFiles*4096

// errArchiveTooLarge is returned by limitedReader once an archive expands past maxArchiveBytes.
var errArchiveTooLarge = errors.New("archive expands past the size limit")

// limitedReader reads from r but fails with errArchiveTooLarge if more than remaining bytes are read. A
// stream that ends exactly at the limit is allowed.
type limitedReader struct {
	r         io.Reader
	remaining int64
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.remaining == 0 {
		// Probe for one more byte so an archive ending exactly at the limit still reaches io.EOF.
		var one [1]byte
		for {
			n, err := l.r.Read(one[:])
			if n > 0 {
				return 0, errArchiveTooLarge
			}
			if err != nil {
				return 0, err
			}
		}
	}
	if int64(len(p)) > l.remaining {
		p = p[:l.remaining]
	}
	n, err := l.r.Read(p)
	l.remaining -= int64(n)
	return n, err
}

// ImportTarGz reads a gzip-compressed tar archive (for example the output of `tar czf skill.tar.gz -C dir .`)
// into files. Only regular files and directory entries are accepted: symlinks, hard links, devices, FIFOs and
// other special entries are rejected. Directory entries and PAX global headers are skipped; the file paths are
// validated by BuildTree. Compression bombs are bounded by the per-file and per-skill limits, the total
// decompressed size limit, and the entry count limit (files plus directories and skipped entries).
func ImportTarGz(r io.Reader) ([]File, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, invalid(CodeInvalidArchive, "file", "the upload is not a gzip archive: "+err.Error())
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(&limitedReader{r: gz, remaining: maxArchiveBytes})
	var files []File
	var total int64
	entries := 0
	archiveTooLarge := func() error {
		return invalid(CodeSkillTooLarge, "files", fmt.Sprintf("the archive expands to more than %d bytes", maxArchiveBytes))
	}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if errors.Is(err, errArchiveTooLarge) {
				return nil, archiveTooLarge()
			}
			return nil, invalid(CodeInvalidArchive, "file", "the tar archive is invalid: "+err.Error())
		}
		entries++
		if entries > 2*MaxFiles {
			return nil, invalid(CodeTooManyFiles, "files", fmt.Sprintf("the archive contains more than %d entries", 2*MaxFiles))
		}
		switch hdr.Typeflag {
		case tar.TypeDir, tar.TypeXGlobalHeader, tar.TypeXHeader:
			continue
		case tar.TypeReg, tar.TypeRegA: //nolint:staticcheck // old archives use TypeRegA for regular files
		case tar.TypeSymlink, tar.TypeLink:
			return nil, invalid(CodeUnsafePath, "file", fmt.Sprintf("the archive contains a link %q, which isn't allowed in a skill", hdr.Name))
		default:
			return nil, invalid(CodeUnsafePath, "file", fmt.Sprintf("the archive contains a special entry %q, which isn't allowed in a skill", hdr.Name))
		}
		if hdr.Size < 0 || hdr.Size > MaxFileSize {
			return nil, invalid(CodeFileTooLarge, "files",
				fmt.Sprintf("%s is %d bytes; a file in a skill may be at most %d bytes (5 MB)", hdr.Name, hdr.Size, MaxFileSize))
		}
		if len(files) >= MaxFiles {
			return nil, invalid(CodeTooManyFiles, "files", fmt.Sprintf("a skill may contain at most %d files", MaxFiles))
		}
		if total > MaxSkillSize {
			return nil, invalid(CodeSkillTooLarge, "files", fmt.Sprintf("the skill is larger than %d bytes (50 MB)", MaxSkillSize))
		}
		// Read one byte past the limit so an entry that lies about its size is caught too.
		data, err := io.ReadAll(io.LimitReader(tr, MaxFileSize+1))
		if err != nil {
			if errors.Is(err, errArchiveTooLarge) {
				return nil, archiveTooLarge()
			}
			return nil, invalid(CodeInvalidArchive, "file", "can't read the archive: "+err.Error())
		}
		if len(data) > MaxFileSize {
			return nil, invalid(CodeFileTooLarge, "files",
				fmt.Sprintf("%s is larger than %d bytes (5 MB)", hdr.Name, MaxFileSize))
		}
		total += int64(len(data))
		if total > MaxSkillSize {
			return nil, invalid(CodeSkillTooLarge, "files", fmt.Sprintf("the skill is larger than %d bytes (50 MB)", MaxSkillSize))
		}
		mode := ModeRegular
		if hdr.Mode&0o111 != 0 {
			mode = ModeExecutable
		}
		files = append(files, File{Path: hdr.Name, Data: data, Mode: mode})
	}
	return files, nil
}

// ExportTarGz writes a tree as a deterministic gzip-compressed tar archive: sorted paths, zero timestamps and
// owners, modes 0644 or 0755. read returns the bytes of a file blob.
func ExportTarGz(w io.Writer, tree Tree, read func(Hash) ([]byte, error)) error {
	files, err := tree.Files(read)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		mode := int64(0o644)
		if f.Mode == ModeExecutable {
			mode = 0o755
		}
		hdr := &tar.Header{
			Name:     f.Path,
			Mode:     mode,
			Size:     int64(len(f.Data)),
			Typeflag: tar.TypeReg,
			ModTime:  time.Unix(0, 0).UTC(),
			Format:   tar.FormatPAX,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return fmt.Errorf("content: write tar header for %s: %w", f.Path, err)
		}
		if _, err := tw.Write(f.Data); err != nil {
			return fmt.Errorf("content: write %s: %w", f.Path, err)
		}
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("content: close tar: %w", err)
	}
	if err := gz.Close(); err != nil {
		return fmt.Errorf("content: close gzip: %w", err)
	}
	return nil
}
