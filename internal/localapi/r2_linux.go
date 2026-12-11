package localapi

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"golang.org/x/sync/errgroup"
)

const objectPrefix = "transfers/"

var (
	r2AccountPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	r2BucketPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
	errObjectStore   = errors.New("temporary object storage unavailable")
	errObjectMissing = errors.New("temporary object has not been uploaded")
)

type r2Config struct {
	Account string `json:"account"`
	Bucket  string `json:"bucket"`
}

// Only the supervisor constructs this client. Raw SDK errors can contain a
// signed request URL, so return stable errors at the storage boundary.
type r2Objects struct {
	client *s3.Client
	signer *s3.PresignClient
	bucket *string
}

func (c r2Config) open() (*r2Objects, error) {
	// Systemd supplies a private file to this unit. Putting credentials in
	// the environment would also pass them to the jailer child.
	dir := os.Getenv("CREDENTIALS_DIRECTORY")
	if !filepath.IsAbs(dir) {
		return nil, errors.New("R2 requires the supervisor systemd credential")
	}
	raw, err := readOperatorFile(filepath.Join(dir, "r2.json"), 4096)
	if err != nil {
		return nil, errors.New("cannot read the supervisor R2 credential")
	}
	defer clear(raw)
	var secret struct {
		Key   string `json:"access_key_id"`
		Value string `json:"secret_access_key"`
	}
	if err := jsonv2.Unmarshal(raw, &secret, jsonv2.RejectUnknownMembers(true)); err != nil {
		return nil, errors.New("invalid supervisor R2 credential")
	}
	return c.client(secret.Key, secret.Value)
}

func (c r2Config) client(key, secret string) (*r2Objects, error) {
	if !r2AccountPattern.MatchString(c.Account) || !r2BucketPattern.MatchString(c.Bucket) {
		return nil, errors.New("invalid R2 account or bucket")
	}
	if key == "" || secret == "" {
		return nil, errors.New("R2 credentials are required by the supervisor")
	}
	client := s3.New(s3.Options{
		Region: "auto", BaseEndpoint: aws.String("https://" + c.Account + ".r2.cloudflarestorage.com"),
		UsePathStyle: true, Credentials: credentials.NewStaticCredentialsProvider(key, secret, ""),
		Retryer: aws.NopRetryer{}, RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
		HTTPClient: &http.Client{Timeout: 90 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	})
	return &r2Objects{client: client, signer: s3.NewPresignClient(client), bucket: aws.String(c.Bucket)}, nil
}

func (o *r2Objects) signPut(ctx context.Context, id string, size int64, ttl time.Duration) (string, error) {
	r, err := o.signer.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket: o.bucket, Key: aws.String(objectPrefix + id), ContentLength: aws.Int64(size),
		IfNoneMatch: aws.String("*"),
	}, s3.WithPresignExpires(ttl))
	if err != nil {
		return "", objectError(ctx, err)
	}
	if r.SignedHeader.Get("Content-Length") != fmt.Sprint(size) || r.SignedHeader.Get("If-None-Match") != "*" {
		return "", errObjectStore
	}
	return r.URL, nil
}

func (o *r2Objects) signGet(ctx context.Context, id string, ttl time.Duration) (string, error) {
	r, err := o.signer.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: o.bucket, Key: aws.String(objectPrefix + id),
	}, s3.WithPresignExpires(ttl))
	if err != nil {
		return "", objectError(ctx, err)
	}
	return r.URL, nil
}

func (o *r2Objects) get(ctx context.Context, id string, size int64, to io.WriterAt) error {
	const part = 4 << 20
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for offset := int64(0); offset < size; offset += part {
		length := min(part, size-offset)
		group.Go(func() error { return o.readRange(ctx, id, size, offset, length, to) })
	}
	return group.Wait()
}

func (o *r2Objects) readRange(ctx context.Context, id string, size, offset, length int64, to io.WriterAt) (failure error) {
	last := offset + length - 1
	r, err := o.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: o.bucket, Key: aws.String(objectPrefix + id), Range: aws.String(fmt.Sprintf("bytes=%d-%d", offset, last)),
	})
	if err != nil {
		return objectError(ctx, err)
	}
	defer func() { failure = errors.Join(failure, objectError(ctx, r.Body.Close())) }()
	if aws.ToString(r.ContentRange) != fmt.Sprintf("bytes %d-%d/%d", offset, last, size) ||
		aws.ToInt64(r.ContentLength) != length {
		return errObjectSize
	}
	n, err := io.Copy(io.NewOffsetWriter(to, offset), io.LimitReader(r.Body, length))
	if err != nil {
		return objectError(ctx, err)
	}
	if n != length {
		return errObjectSize
	}
	return nil
}

func (o *r2Objects) put(ctx context.Context, id string, size int64, body io.ReadSeeker) error {
	_, err := o.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: o.bucket, Key: aws.String(objectPrefix + id), ContentLength: aws.Int64(size), Body: body,
		ContentType: aws.String("application/octet-stream"), IfNoneMatch: aws.String("*"),
	})
	return objectError(ctx, err)
}

func (o *r2Objects) remove(ctx context.Context, id string) error {
	_, err := o.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: o.bucket, Key: aws.String(objectPrefix + id)})
	return objectError(ctx, err)
}

func objectError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var problem smithy.APIError
	if errors.As(err, &problem) && problem.ErrorCode() == "NoSuchKey" {
		return errObjectMissing
	}
	return errObjectStore
}
