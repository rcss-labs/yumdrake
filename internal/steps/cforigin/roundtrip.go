package cforigin

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// LossyConfigError says that the AWS SDK of this build would not send a
// configuration back as CloudFront gave it: a setting it does not know (one
// newer than the SDK) would be dropped from the update, and an update replaces
// the whole configuration. Nothing was sent.
type LossyConfigError struct{ Element string }

func (e *LossyConfigError) Error() string {
	return "the distribution uses a setting this version cannot send back unchanged: " + e.Element
}

// sdkAPI is the real CloudFront client with a guard on UpdateDistribution: it
// keeps the XML of the configuration it last read and, before sending an
// update, compares it with the XML the SDK is about to send. The two may differ
// only in the target origin ids (the one change the step makes), the order of
// elements (it carries no meaning to CloudFront, except inside lists) and
// whitespace. Anything else lost or added stops the update before it is sent.
type sdkAPI struct {
	*cloudfront.Client
	mu   sync.Mutex
	read map[string]map[string]string // distribution id -> leaf paths of the last configuration read
}

func newSDKAPI(client *cloudfront.Client) *sdkAPI {
	return &sdkAPI{Client: client, read: map[string]map[string]string{}}
}

func (a *sdkAPI) GetDistributionConfig(ctx context.Context, in *cloudfront.GetDistributionConfigInput, opts ...func(*cloudfront.Options)) (*cloudfront.GetDistributionConfigOutput, error) {
	var raw []byte
	capture := func(o *cloudfront.Options) {
		o.APIOptions = append(o.APIOptions, func(stack *middleware.Stack) error {
			return stack.Deserialize.Add(middleware.DeserializeMiddlewareFunc("cforigin-capture-config",
				func(ctx context.Context, in middleware.DeserializeInput, next middleware.DeserializeHandler) (middleware.DeserializeOutput, middleware.Metadata, error) {
					out, md, err := next.HandleDeserialize(ctx, in)
					if response, ok := out.RawResponse.(*smithyhttp.Response); ok && response.Body != nil && err == nil {
						body, readErr := io.ReadAll(response.Body)
						if readErr == nil {
							raw = body
							response.Body = io.NopCloser(bytes.NewReader(body))
						}
					}
					return out, md, err
				}), middleware.After)
		})
	}
	out, err := a.Client.GetDistributionConfig(ctx, in, append(opts, capture)...)
	if err == nil {
		leaves, parseErr := leafPaths(raw)
		a.mu.Lock()
		if parseErr != nil {
			delete(a.read, aws.ToString(in.Id))
		} else {
			a.read[aws.ToString(in.Id)] = leaves
		}
		a.mu.Unlock()
	}
	return out, err
}

func (a *sdkAPI) UpdateDistribution(ctx context.Context, in *cloudfront.UpdateDistributionInput, opts ...func(*cloudfront.Options)) (*cloudfront.UpdateDistributionOutput, error) {
	id := aws.ToString(in.Id)
	a.mu.Lock()
	before := a.read[id]
	a.mu.Unlock()
	guard := func(o *cloudfront.Options) {
		o.APIOptions = append(o.APIOptions, func(stack *middleware.Stack) error {
			return stack.Build.Add(middleware.BuildMiddlewareFunc("cforigin-roundtrip-guard",
				func(ctx context.Context, in middleware.BuildInput, next middleware.BuildHandler) (middleware.BuildOutput, middleware.Metadata, error) {
					request, ok := in.Request.(*smithyhttp.Request)
					if !ok || request.GetStream() == nil {
						return middleware.BuildOutput{}, middleware.Metadata{}, &LossyConfigError{Element: "(the request cannot be inspected)"}
					}
					body, err := io.ReadAll(request.GetStream())
					if err != nil {
						return middleware.BuildOutput{}, middleware.Metadata{}, err
					}
					if request, err = request.SetStream(bytes.NewReader(body)); err != nil {
						return middleware.BuildOutput{}, middleware.Metadata{}, err
					}
					in.Request = request
					after, err := leafPaths(body)
					if err != nil {
						return middleware.BuildOutput{}, middleware.Metadata{}, &LossyConfigError{Element: "(the request cannot be read)"}
					}
					if element := firstDifference(before, after); element != "" {
						return middleware.BuildOutput{}, middleware.Metadata{}, &LossyConfigError{Element: element}
					}
					return next.HandleBuild(ctx, in)
				}), middleware.After)
		})
	}
	return a.Client.UpdateDistribution(ctx, in, append(opts, guard)...)
}

// leafPaths parses the XML and lists every element that holds text (an empty
// element too) by its path. Repeated items of a list are told apart by their
// position, because the order of a list is data; the other children of an
// element are not ordered, so the path alone names them.
func leafPaths(raw []byte) (map[string]string, error) {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	type frame struct {
		path     string
		text     strings.Builder
		children int
	}
	var stack []*frame
	out := map[string]string{}
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			path := "/" + tok.Name.Local
			if len(stack) > 0 {
				parent := stack[len(stack)-1]
				path = parent.path + "/" + tok.Name.Local
				if strings.HasSuffix(parent.path, "/Items") {
					path = fmt.Sprintf("%s[%d]/%s", parent.path, parent.children, tok.Name.Local)
				}
				parent.children++
			}
			stack = append(stack, &frame{path: path})
		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].text.Write(tok)
			}
		case xml.EndElement:
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if top.children == 0 {
				out[top.path] = strings.TrimSpace(top.text.String())
			}
		}
	}
	return out, nil
}

var indexOrItems = regexp.MustCompile(`/Items(\[\d+\])?`)

// firstDifference names the first element (in path order) that was read and is
// not sent back as it was, or is sent and was not read; "" when they agree. The
// value of a TargetOriginId is not compared: it is the one thing the step changes.
func firstDifference(read, sent map[string]string) string {
	if read == nil {
		return "(the configuration read is not known)"
	}
	var paths []string
	for p := range read {
		paths = append(paths, p)
	}
	for p := range sent {
		if _, ok := read[p]; !ok {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	for _, p := range paths {
		a, inRead := read[p]
		b, inSent := sent[p]
		if inRead && inSent && (a == b || strings.HasSuffix(p, "/TargetOriginId")) {
			continue
		}
		name := strings.TrimPrefix(indexOrItems.ReplaceAllString(p, ""), "/DistributionConfig/")
		return name
	}
	return ""
}
