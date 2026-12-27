package shadowfs

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"
)

var ErrBucketUnreachable = errors.New("S3 bucket unreachable")

// StorageCheck describes the checks a process can perform on this installation.
type StorageCheck struct {
	SkipLocal     bool
	AllowMismatch bool
}

type sampleCounts struct {
	older, olderMissing, olderFound   int
	newer, newerMissing, newerFound   int
	denied, timedOut, failed, skipped int
}

func olderSize(n int) int {
	if n < 10 {
		return n
	}
	return min(20, (n+1)/2)
}

func countSample(files []sampledFile, cache lookupCache, stable map[sampledFile]bool) sampleCounts {
	var c sampleCounts
	for i, file := range files {
		result := cache[file]
		if result == lookupMissing && !stable[file] {
			continue
		}
		total, missing, found := &c.older, &c.olderMissing, &c.olderFound
		if i >= olderSize(len(files)) {
			total, missing, found = &c.newer, &c.newerMissing, &c.newerFound
		}
		*total++
		switch result {
		case lookupPresent:
			*found++
		case lookupMissing:
			*missing++
		case lookupDenied:
			c.denied++
		case lookupTimeout:
			c.timedOut++
		case lookupFailed:
			c.failed++
		case lookupSkipped:
			c.skipped++
		}
	}
	return c
}

type storageVerdict int

const (
	storageOK storageVerdict = iota
	storageIncomplete
	storageUncertain
	storageMismatch
)

func (c sampleCounts) verdict() storageVerdict {
	switch {
	case c.olderFound == 0 && 2*c.olderMissing > c.older:
		return storageMismatch
	case c.olderFound == 0:
		return storageUncertain
	case c.olderFound+c.newerFound < c.older+c.newer:
		return storageIncomplete
	default:
		return storageOK
	}
}

func (u *UnifiedShadowFS) locationName(loc storageLocation) string {
	if loc.backend == "local" {
		return fmt.Sprintf("library folder %q", u.basePath)
	}
	host := "not configured"
	if b, ok := u.s3.(*S3Backend); ok {
		host = "unknown host"
		if endpoint := b.client.Options().BaseEndpoint; endpoint != nil {
			if parsed, err := url.Parse(*endpoint); err == nil && parsed.Host != "" {
				host = parsed.Host
			}
		}
	}
	name := fmt.Sprintf("S3 bucket %q on %s", loc.bucket, host)
	if loc.group != "" {
		name += ", " + string(loc.group)
	}
	switch loc.group {
	case activityGroup:
		name += " (check S3_BUCKET_ACTIVITY)"
	case mediaGroup:
		name += " (check S3_BUCKET_MEDIA)"
	}
	return name
}

// Refresh the readiness cache, but never trust a cached result before
// interpreting a missing object as evidence about the bucket.
func (u *UnifiedShadowFS) checkBuckets(ctx context.Context) (err error) {
	defer func() {
		u.s3PingOK.Store(err == nil)
		u.s3PingAt.Store(time.Now().Unix())
	}()
	b, ok := u.s3.(*S3Backend)
	if !ok {
		return fmt.Errorf("%w: S3 not configured", ErrBucketUnreachable)
	}
	for _, bucket := range u.configuredBuckets() {
		if err := b.PingBucket(ctx, bucket); err != nil {
			return fmt.Errorf("%w: %s (%s)", ErrBucketUnreachable, u.locationName(storageLocation{backend: "s3", bucket: bucket}), bucketFailure(err))
		}
	}
	return nil
}

// Use only typed causes and numeric status codes. The wrapped request
// can contain an endpoint with credentials or a signed URL.
func bucketFailure(err error) string {
	switch lookupError(err) {
	case lookupDenied:
		return "permission denied"
	case lookupTimeout:
		return "timeout"
	}
	if status, ok := errors.AsType[storageHTTPError](err); ok && status.HTTPStatusCode() > 0 {
		if status.HTTPStatusCode() == http.StatusNotFound {
			return "bucket not found (HTTP 404)"
		}
		return fmt.Sprintf("HTTP %d", status.HTTPStatusCode())
	}
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return "host name could not be resolved"
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return "connection refused"
	}
	_, certificate := errors.AsType[*tls.CertificateVerificationError](err)
	_, header := errors.AsType[tls.RecordHeaderError](err)
	_, alert := errors.AsType[tls.AlertError](err)
	op, network := errors.AsType[*net.OpError](err)
	if certificate || header || alert || errors.Is(err, http.ErrSchemeMismatch) || network && (op.Op == "remote error" || op.Op == "local error") {
		return "TLS failure"
	}
	return "storage request failed"
}

// CheckStorage checks bucket reachability before interpreting any object
// misses. The write target gets the full budget before any secondary reads.
func (u *UnifiedShadowFS) CheckStorage(ctx context.Context, opts StorageCheck) error {
	return u.checkStorage(ctx, opts, "")
}

// Both migration directions need S3 connectivity. Only the destination
// participates in sampling and an empty destination is allowed.
func (u *UnifiedShadowFS) checkStorage(parent context.Context, opts StorageCheck, onlyBackend string) error {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	target := u.target.Load().(string)
	if target == "s3" || onlyBackend != "" {
		if err := u.checkBuckets(ctx); err != nil {
			return err
		}
	}
	inventory, err := u.inventory(ctx, onlyBackend)
	if err != nil {
		return registryUnavailable()
	}
	if opts.unmigrated(inventory, target) {
		// Confirm that the last record did not move between locations.
		inventory, err = u.inventory(ctx, onlyBackend)
		if err != nil {
			return registryUnavailable()
		}
		if opts.unmigrated(inventory, target) {
			if err := opts.reject(u.migrationHint(target)); err != nil {
				return err
			}
		}
	}
	if err := u.checkLocations(ctx, opts, inventory, target, true); err != nil {
		return err
	}
	return u.checkLocations(ctx, opts, inventory, otherBackend(target), false)
}

func (opts StorageCheck) unmigrated(inventory registryInventory, target string) bool {
	return (target != "local" || !opts.SkipLocal) && len(inventory) > 0 && !inventory.has(target)
}

func (u *UnifiedShadowFS) migrationHint(target string) string {
	loc := storageLocation{backend: target}
	setup := "Mount the original library and configure the destination S3 buckets."
	if target == "s3" {
		loc.bucket = u.s3BucketDefault
	} else {
		setup = "Mount the destination library and restore the original S3_* connection settings, bucket names and credentials. For bundled storage, set S3_ENDPOINT=http://garage:3900, S3_REGION=us-east-1 and S3_FORCE_PATH_STYLE=true in .env and run ./scripts/compose.sh --profile s3 up -d garage."
	}
	command := "./scripts/compose.sh run --rm api /api migrate-storage -target=" + target
	return fmt.Sprintf("%s has no registered files. Files are still on the other backend. Stop both services with ./scripts/compose.sh stop api ml. %s Then run %s --dry-run. If it succeeds, run %s", u.locationName(loc), setup, command, command)
}

func otherBackend(target string) string {
	if target == "s3" {
		return "local"
	}
	return "s3"
}

func (i registryInventory) has(backend string) bool {
	for loc := range i {
		if loc.backend == backend {
			return true
		}
	}
	return false
}

func registryUnavailable() error {
	slog.Warn("storage not checked: file registry unavailable")
	return nil
}

func (opts StorageCheck) reject(message string) error {
	if opts.AllowMismatch {
		slog.Warn(message + ". Continuing because SKADIA_ALLOW_STORAGE_MISMATCH=true")
		return nil
	}
	return errors.New(message + ". Only for confirmed loss or an intentional split, set SKADIA_ALLOW_STORAGE_MISMATCH=true")
}

func (u *UnifiedShadowFS) checkLocations(ctx context.Context, opts StorageCheck, inventory registryInventory, backend string, primary bool) error {
	if !inventory.has(backend) || backend == "local" && opts.SkipLocal {
		return nil
	}
	if backend == "s3" && !primary {
		if err := u.checkBuckets(ctx); err != nil {
			slog.Warn("secondary storage not checked", "reason", err)
			return nil
		}
	}
	be, err := u.backendFor(backend)
	if err != nil {
		slog.Warn("storage not checked: backend not configured", "backend", backend)
		return nil
	}
	var wg sync.WaitGroup
	failures := make(chan error, len(inventory))
	for loc, kinds := range inventory {
		if loc.backend != backend {
			continue
		}
		wg.Go(func() {
			counts, err := u.checkSample(ctx, be, loc, kinds)
			if err != nil {
				slog.Warn("storage not checked: file registry unavailable", "location", u.locationName(loc))
				return
			}
			if err := counts.report(u.locationName(loc), loc.backend, primary, opts); err != nil {
				failures <- err
			}
		})
	}
	wg.Wait()
	close(failures)
	var errs []error
	for err := range failures {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (u *UnifiedShadowFS) checkSample(ctx context.Context, be StorageBackend, loc storageLocation, kinds []string) (sampleCounts, error) {
	deadline, _ := ctx.Deadline()
	// Leave time to re-read the missing rows even if other probes hang.
	probes, cancel := context.WithDeadline(ctx, deadline.Add(-time.Until(deadline)/10))
	defer cancel()
	cache := lookupCache{}
	for attempt := range 2 {
		files, err := u.sampleFiles(ctx, loc, kinds)
		if err != nil || len(files) == 0 {
			return sampleCounts{}, err
		}
		cache.probe(probes, files, 40, func(ctx context.Context, f sampledFile) lookupResult { return lookupFile(ctx, be, loc, f) })
		stable, err := u.unchangedMissing(ctx, loc, files, cache)
		if err != nil {
			return sampleCounts{}, err
		}
		counts := countSample(files, cache, stable)
		if counts.older > 0 || attempt == 1 {
			return counts, nil
		}
		inventory, err := u.inventory(ctx, loc.backend)
		if err != nil {
			return sampleCounts{}, err
		}
		kinds = inventory[loc]
	}
	return sampleCounts{}, nil
}

func (c sampleCounts) summary() string {
	var parts []string
	if c.olderMissing > 0 {
		parts = append(parts, fmt.Sprintf("missing %d of %d older files", c.olderMissing, c.older))
	}
	if c.newerMissing > 0 {
		parts = append(parts, fmt.Sprintf("missing %d of %d newer files", c.newerMissing, c.newer))
	}
	for _, item := range []struct {
		name  string
		count int
	}{
		{"permission denied", c.denied}, {"timeout", c.timedOut}, {"other errors", c.failed}, {"skipped", c.skipped},
	} {
		if item.count > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", item.name, item.count))
		}
	}
	return strings.Join(parts, ", ")
}

func (c sampleCounts) report(location, backend string, primary bool, opts StorageCheck) error {
	v := c.verdict()
	if v == storageOK {
		return nil
	}
	if c.older+c.newer == 0 {
		slog.Warn("storage not checked: no stable searchable files", "location", location)
		return nil
	}
	msg := location + ": " + c.summary()
	switch v {
	case storageMismatch:
		if backend == "local" {
			msg += ". Check the library mount and whether the move completed"
		} else {
			msg += ". Check the bucket settings and whether the move completed"
		}
		if c.newerFound > 0 {
			msg += ". Newer files are present. If you switched storage, combine both sets of files in one place first. Do not switch back before doing so. If older files were moved or deleted, restore them"
		}
		if primary {
			return opts.reject(msg)
		}
	case storageUncertain:
		msg += ". Could not verify storage"
	}
	if c.olderMissing+c.newerMissing > 0 && !opts.AllowMismatch {
		msg += ". Nightly reconciliation may remove records of missing files"
	}
	slog.Warn(msg)
	return nil
}
