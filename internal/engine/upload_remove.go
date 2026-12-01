package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"

	"github.com/fabsau/sweeparr/internal/config"
	"golang.org/x/sys/unix"
)

func uploadFileHash(ctx context.Context, file *os.File) ([]byte, error) {
	hash := sha256.New()
	buffer := make([]byte, 128<<10)
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		n, err := file.Read(buffer)
		_, _ = hash.Write(buffer[:n])
		if errors.Is(err, io.EOF) {
			return hash.Sum(nil), nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// Move the original into a private directory before removing it. An atomic
// no-replace rename and inode check prevent a changed pathname from being deleted.
func removeVerifiedUpload(ctx context.Context, file *os.File, expected os.FileInfo, mapping *config.UploadMapping, relative, staging, group string) error {
	mount, err := os.OpenRoot(mapping.VerifiedRemoteMount)
	if err != nil {
		return errors.New("remote mount is unavailable; local file retained")
	}
	defer mount.Close()
	remote, err := mount.OpenFile(path.Join(mapping.Destination, relative), os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return errors.New("remote copy is unavailable on the mount; local file retained")
	}
	defer remote.Close()
	info, err := remote.Stat()
	if err != nil || !info.Mode().IsRegular() || os.SameFile(info, expected) || info.Size() != expected.Size() {
		return errors.New("remote copy did not pass verification; local file retained")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return errors.New("local file could not be verified")
	}
	localHash, err := uploadFileHash(ctx, file)
	if err != nil {
		return errors.New("local file could not be verified")
	}
	remoteHash, err := uploadFileHash(ctx, remote)
	if err != nil || !bytes.Equal(localHash, remoteHash) {
		return errors.New("remote checksum did not match; local file retained")
	}
	visible, err := mount.Stat(path.Join(mapping.Destination, relative))
	if err != nil || !os.SameFile(info, visible) || visible.Size() != info.Size() || !visible.ModTime().Equal(info.ModTime()) {
		return errors.New("remote file changed during verification; local file retained")
	}
	current, err := file.Stat()
	if err != nil || uploadIdentity(current) != uploadIdentity(expected) {
		return errSourceChanged
	}
	source, err := os.OpenRoot(mapping.Source)
	if err != nil {
		return errSourceChanged
	}
	defer source.Close()
	parent, err := source.Open(filepath.Dir(relative))
	if err != nil {
		return errSourceChanged
	}
	defer parent.Close()
	stage, err := os.Open(staging)
	if err != nil {
		return errors.New("private upload staging directory is unavailable")
	}
	defer stage.Close()
	name, claim := filepath.Base(relative), group+".remove"
	if err := unix.Renameat2(int(parent.Fd()), name, int(stage.Fd()), claim, unix.RENAME_NOREPLACE); err != nil {
		return errors.New("could not safely move local file to staging")
	}
	staged, err := os.Lstat(filepath.Join(staging, claim))
	if err != nil || !os.SameFile(staged, expected) || uploadIdentity(staged) != uploadIdentity(expected) {
		_ = unix.Renameat2(int(stage.Fd()), claim, int(parent.Fd()), name, unix.RENAME_NOREPLACE)
		return errors.New("local file changed during removal; check the upload staging directory")
	}
	if err := unix.Unlinkat(int(stage.Fd()), claim, 0); err != nil {
		_ = unix.Renameat2(int(stage.Fd()), claim, int(parent.Fd()), name, unix.RENAME_NOREPLACE)
		return errors.New("could not remove verified local file; check the upload staging directory")
	}
	return nil
}
