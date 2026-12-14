package vfs

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

// installCopy always allocates a new inode on the destination filesystem.
// Only the temporary copy is linked for no-clobber publication. The original
// media file never shares an inode with a VFS copy.
func installCopy(destination string, src io.Reader, limit int64, replace bool) error {
	temp := filepath.Join(filepath.Dir(destination), ".shokolo-copy-"+uuid.NewString())
	out, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return err
	}
	defer os.Remove(temp)
	n, err := io.Copy(out, io.LimitReader(src, limit+1))
	if n > limit {
		err = errors.New("vfs: copy exceeds size limit")
	}
	if err == nil {
		err = out.Sync()
	}
	closeErr := out.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if replace {
		return os.Rename(temp, destination)
	}
	return os.Link(temp, destination)
}
