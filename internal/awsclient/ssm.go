package awsclient

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

type SSMParameter struct {
	Name         string
	LastModified time.Time
}

type SSMClient struct {
	client *ssm.Client
}

func NewSSMClient(client *ssm.Client) *SSMClient {
	return &SSMClient{client: client}
}

func (c *SSMClient) GetSecret(ctx context.Context, name string) (string, error) {
	out, err := c.client.GetParameter(ctx, &ssm.GetParameterInput{
		Name:           aws.String(name),
		WithDecryption: aws.Bool(true),
	})
	if err != nil {
		return "", fmt.Errorf("get ssm parameter %s: %w", name, err)
	}
	if out.Parameter == nil || out.Parameter.Value == nil {
		return "", fmt.Errorf("ssm parameter %s has nil value", name)
	}
	return aws.ToString(out.Parameter.Value), nil
}

func (c *SSMClient) PutJITConfig(ctx context.Context, name, value, kmsKeyID, ownerUserID string, expiresAt time.Time) error {
	input := &ssm.PutParameterInput{
		Name:      aws.String(name),
		Value:     aws.String(value),
		Type:      ssmtypes.ParameterTypeSecureString,
		Tier:      ssmtypes.ParameterTierStandard,
		Overwrite: aws.Bool(false),
		Tags: []ssmtypes.Tag{
			{Key: aws.String(TagManaged), Value: aws.String(TagManagedValue)},
			{Key: aws.String(TagOwnerUserID), Value: aws.String(ownerUserID)},
			{Key: aws.String(TagExpiresAt), Value: aws.String(strconv.FormatInt(expiresAt.Unix(), 10))},
		},
	}
	if strings.TrimSpace(kmsKeyID) != "" {
		input.KeyId = aws.String(strings.TrimSpace(kmsKeyID))
	}

	if _, err := c.client.PutParameter(ctx, input); err != nil {
		return fmt.Errorf("put ssm parameter %s: %w", name, err)
	}
	return nil
}

func (c *SSMClient) DeleteParameter(ctx context.Context, name string) error {
	_, err := c.client.DeleteParameter(ctx, &ssm.DeleteParameterInput{
		Name: aws.String(name),
	})
	if err == nil {
		return nil
	}
	var notFound *ssmtypes.ParameterNotFound
	if errors.As(err, &notFound) {
		return nil
	}
	return fmt.Errorf("delete ssm parameter %s: %w", name, err)
}

func (c *SSMClient) ListJITParameters(ctx context.Context, prefix string) ([]SSMParameter, error) {
	input := &ssm.GetParametersByPathInput{
		Path:           aws.String(prefix),
		Recursive:      aws.Bool(true),
		WithDecryption: aws.Bool(false),
	}

	paginator := ssm.NewGetParametersByPathPaginator(c.client, input)
	var params []SSMParameter
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list ssm parameters under %s: %w", prefix, err)
		}
		for _, p := range page.Parameters {
			params = append(params, SSMParameter{
				Name:         aws.ToString(p.Name),
				LastModified: aws.ToTime(p.LastModifiedDate),
			})
		}
	}
	return params, nil
}
