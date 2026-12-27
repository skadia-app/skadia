// Package storagecleanup provides removal operations shared by account stores.
package storagecleanup

import (
	"context"
	"errors"
	"net/http"
	"os"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

func Denied(err error) bool {
	if errors.Is(err, os.ErrPermission) {
		return true
	}
	if code, ok := errors.AsType[interface {
		error
		ErrorCode() string
	}](err); ok && code.ErrorCode() == "AccessDenied" {
		return true
	}
	status, ok := errors.AsType[interface {
		error
		HTTPStatusCode() int
	}](err)
	return ok && (status.HTTPStatusCode() == http.StatusForbidden || status.HTTPStatusCode() == http.StatusUnauthorized)
}

type BatchDeleter interface {
	DeleteObjects(context.Context, *s3.DeleteObjectsInput, ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error)
}

// A request error affects the whole batch. Otherwise each key needs one
// explicit confirmation. Never include a response key or message in logs.
var ErrUnconfirmed = errors.New("unconfirmed object removal")

func DeleteKeys(ctx context.Context, client BatchDeleter, bucket string, keys []string) (map[string]error, error) {
	objects := make([]s3types.ObjectIdentifier, len(keys))
	for i, key := range keys {
		objects[i].Key = aws.String(key)
	}
	out, err := client.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String(bucket), Delete: &s3types.Delete{Objects: objects, Quiet: aws.Bool(false)}})
	if err != nil {
		return nil, err
	}
	result := map[string]error{}
	for _, obj := range out.Deleted {
		key := aws.ToString(obj.Key)
		if _, duplicate := result[key]; duplicate {
			result[key] = ErrUnconfirmed
		} else {
			result[key] = nil
		}
	}
	for _, obj := range out.Errors {
		if obj.Key == nil {
			return nil, ErrUnconfirmed
		}
		result[*obj.Key] = ErrUnconfirmed
		if aws.ToString(obj.Code) == "AccessDenied" {
			result[*obj.Key] = os.ErrPermission
		}
	}
	for _, key := range keys {
		if _, ok := result[key]; !ok {
			result[key] = ErrUnconfirmed
		}
	}
	return result, nil
}
