package shadowfs

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const markerDir = ".skadia/purge"

var errMarker = errors.New("marker content or location changed")

func (p *accountPurge) marker(s *purgePlace) (string, string) {
	key := markerDir + "/" + p.user
	if s.backend == "s3" {
		key += "/" + string(s.group)
	}
	body := strings.Join([]string{"skadia-purge-v1", key, s.backend, s.bucket, ""}, "\n")
	return key, body
}

func (p *accountPurge) available(ctx context.Context, s *purgePlace) error {
	if s.backend == "s3" {
		return checkS3BucketReadable(ctx, p.remote, s.bucket)
	}
	if p.root == nil {
		return fs.ErrNotExist
	}
	dir, err := p.root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	if _, err := dir.ReadDir(1); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return p.sameRoot()
}

func (p *accountPurge) sameRoot() error {
	pinned, err := p.root.Stat(".")
	if err != nil {
		return err
	}
	current, err := os.Stat(p.basePath)
	if err != nil || !os.SameFile(pinned, current) {
		return errors.New("library root changed")
	}
	return nil
}

func (p *accountPurge) readMarker(ctx context.Context, s *purgePlace) (bool, error) {
	key, want := p.marker(s)
	var r io.ReadCloser
	var err error
	if s.backend == "s3" {
		r, err = p.remote.Read(ctx, key, &BackendOpts{Bucket: s.bucket})
	} else {
		var info os.FileInfo
		info, err = localFileInfo(p.root, key)
		if err == nil {
			if !info.Mode().IsRegular() {
				return false, errMarker
			}
			r, err = p.root.Open(key)
		}
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, int64(len(want)+1)))
	if err != nil {
		return false, err
	}
	if string(data) != want {
		return false, errMarker
	}
	return true, nil
}

func (s *purgePlace) markerFailure(reason string) error {
	if s.backend == "s3" {
		return s.failure(1, reason+", restore the former bucket or storage setting or check the marker under "+markerDir)
	}
	return s.failure(1, reason+", restore the former storage location or check the marker under "+markerDir)
}

func (p *accountPurge) confirm(ctx context.Context, s *purgePlace) error {
	ok, err := p.readMarker(ctx, s)
	if err == nil && !ok {
		err = fs.ErrNotExist
	}
	if err == nil && s.backend == "local" {
		err = p.sameRoot()
	}
	if err != nil {
		p.logFailure(s, "", "confirm marker", err)
		return s.markerFailure("storage or marker changed")
	}
	return nil
}

// Publish a synced file without replacing an existing name. The caller
// syncs the directories before the first deletion.
func (p *accountPurge) writeMarker(ctx context.Context, s *purgePlace) error {
	key, body := p.marker(s)
	if s.backend == "s3" {
		_, err := p.remote.client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key), Body: strings.NewReader(body)})
		return err
	}
	if err := p.root.MkdirAll(markerDir, 0700); err != nil {
		return err
	}
	if err := checkParents(p.root, key); err != nil {
		return err
	}
	tmp := p.pendingMarker()
	if err := p.removePending(tmp); err != nil {
		return err
	}
	if err := p.stageMarker(tmp, body); err != nil {
		return err
	}
	p.changed("marker staged")
	// The account lock serializes writers of this marker. After losing it,
	// the temporary name can belong to the next writer.
	if err := p.held(ctx); err != nil {
		return err
	}
	if _, err := p.root.Lstat(key); err == nil {
		return fs.ErrExist
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := p.root.Rename(tmp, key); err != nil {
		return err
	}
	p.changed("marker renamed")
	return nil
}

// An earlier run may have stopped between the rename and the sync, so repeat
// this for a marker that already exists.
func (p *accountPurge) syncMarker() error {
	for _, name := range []string{markerDir, ".skadia", "."} {
		dir, err := p.root.Open(name)
		if err != nil {
			return err
		}
		if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
			return err
		}
		p.changed("marker directory synced")
	}
	return nil
}

func (p *accountPurge) finish(ctx context.Context) error {
	var remaining int
	if err := p.lock.Conn().QueryRow(ctx, `SELECT count(*) FROM user_files WHERE user_id=$1`, p.user).Scan(&remaining); err != nil {
		return registryFailure("read failure")
	}
	if remaining > 0 {
		return registryFailure("registrations remaining")
	}
	for _, s := range p.order {
		if !s.marked {
			continue
		}
		if err := p.held(ctx); err != nil {
			return err
		}
		if err := p.confirm(ctx, s); err != nil {
			return err
		}
		err := p.removeMarker(ctx, s)
		if err != nil {
			p.logFailure(s, "", "remove marker", err)
			return s.failure(1, "marker removal failure")
		}
		p.changed("marker removed")
	}
	if p.root != nil {
		s := p.place("local", "")
		if err := p.removePending(p.pendingMarker()); err != nil {
			p.logFailure(s, "", "remove pending marker", err)
			return s.failure(1, "pending marker cleanup failure")
		}
		for _, dir := range []string{markerDir, ".skadia"} {
			if err := p.removeEmpty(dir); err != nil {
				p.logFailure(s, "", "remove marker directory", err)
				return s.failure(1, "marker directory cleanup failure")
			}
		}
	}
	return p.held(ctx)
}

func (p *accountPurge) pendingMarker() string {
	return markerDir + "/.pending-" + p.user
}

func (p *accountPurge) removePending(name string) error {
	info, err := localFileInfo(p.root, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errMarker
	}
	if err := p.root.Remove(name); err != nil {
		return err
	}
	p.changed("pending marker removed")
	return nil
}

func (p *accountPurge) stageMarker(tmp, body string) (err error) {
	f, err := p.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	p.changed("pending marker created")
	if _, err := f.WriteString(body); err != nil {
		return err
	}
	p.changed("pending marker written")
	return f.Sync()
}

func (p *accountPurge) removeMarker(ctx context.Context, s *purgePlace) error {
	key, _ := p.marker(s)
	if s.backend == "local" {
		return p.root.Remove(key)
	}
	failures, err := p.remote.deleteKeys(ctx, s.bucket, []string{key})
	if err != nil {
		return err
	}
	return failures[key]
}
