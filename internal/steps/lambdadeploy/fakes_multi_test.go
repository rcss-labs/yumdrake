package lambdadeploy

import (
	"context"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
)

// fakeLambdas is several functions behind one client: each call goes to the
// fakeLambda of its FunctionName, and order records "<api> <function>" for
// every call, so a test can check the order across functions.
type fakeLambdas struct {
	mu    sync.Mutex
	fns   map[string]*fakeLambda
	order []string
}

// newFakeLambdas makes one fakeLambda (as newFakeLambda, alias live on 7) per name.
func newFakeLambdas(names ...string) *fakeLambdas {
	m := &fakeLambdas{fns: map[string]*fakeLambda{}}
	for _, name := range names {
		m.fns[name] = newFakeLambda()
	}
	return m
}

func (m *fakeLambdas) of(api string, function *string) (*fakeLambda, error) {
	name := aws.ToString(function)
	m.mu.Lock()
	m.order = append(m.order, api+" "+name)
	f := m.fns[name]
	m.mu.Unlock()
	if f == nil {
		return nil, &lambdatypes.ResourceNotFoundException{Message: aws.String("secret detail")}
	}
	return f, nil
}

// calls lists the "<api> <function>" calls made so far, in order.
func (m *fakeLambdas) calls() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.order...)
}

func (m *fakeLambdas) GetFunction(ctx context.Context, in *lambda.GetFunctionInput, o ...func(*lambda.Options)) (*lambda.GetFunctionOutput, error) {
	f, err := m.of("lambda:GetFunction", in.FunctionName)
	if err != nil {
		return nil, err
	}
	return f.GetFunction(ctx, in, o...)
}

func (m *fakeLambdas) GetFunctionConfiguration(ctx context.Context, in *lambda.GetFunctionConfigurationInput, o ...func(*lambda.Options)) (*lambda.GetFunctionConfigurationOutput, error) {
	f, err := m.of("lambda:GetFunctionConfiguration", in.FunctionName)
	if err != nil {
		return nil, err
	}
	return f.GetFunctionConfiguration(ctx, in, o...)
}

func (m *fakeLambdas) UpdateFunctionCode(ctx context.Context, in *lambda.UpdateFunctionCodeInput, o ...func(*lambda.Options)) (*lambda.UpdateFunctionCodeOutput, error) {
	f, err := m.of("lambda:UpdateFunctionCode", in.FunctionName)
	if err != nil {
		return nil, err
	}
	return f.UpdateFunctionCode(ctx, in, o...)
}

func (m *fakeLambdas) PublishVersion(ctx context.Context, in *lambda.PublishVersionInput, o ...func(*lambda.Options)) (*lambda.PublishVersionOutput, error) {
	f, err := m.of("lambda:PublishVersion", in.FunctionName)
	if err != nil {
		return nil, err
	}
	return f.PublishVersion(ctx, in, o...)
}

func (m *fakeLambdas) ListVersionsByFunction(ctx context.Context, in *lambda.ListVersionsByFunctionInput, o ...func(*lambda.Options)) (*lambda.ListVersionsByFunctionOutput, error) {
	f, err := m.of("lambda:ListVersionsByFunction", in.FunctionName)
	if err != nil {
		return nil, err
	}
	return f.ListVersionsByFunction(ctx, in, o...)
}

func (m *fakeLambdas) GetAlias(ctx context.Context, in *lambda.GetAliasInput, o ...func(*lambda.Options)) (*lambda.GetAliasOutput, error) {
	f, err := m.of("lambda:GetAlias", in.FunctionName)
	if err != nil {
		return nil, err
	}
	return f.GetAlias(ctx, in, o...)
}

func (m *fakeLambdas) UpdateAlias(ctx context.Context, in *lambda.UpdateAliasInput, o ...func(*lambda.Options)) (*lambda.UpdateAliasOutput, error) {
	f, err := m.of("lambda:UpdateAlias", in.FunctionName)
	if err != nil {
		return nil, err
	}
	return f.UpdateAlias(ctx, in, o...)
}

func (m *fakeLambdas) Invoke(ctx context.Context, in *lambda.InvokeInput, o ...func(*lambda.Options)) (*lambda.InvokeOutput, error) {
	f, err := m.of("lambda:Invoke", in.FunctionName)
	if err != nil {
		return nil, err
	}
	return f.Invoke(ctx, in, o...)
}
