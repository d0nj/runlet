package awsclient

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/smithy-go"
)

const (
	TagManaged      = "runlet:managed"
	TagManagedValue = "true"
	TagJobID        = "runlet:job-id"
	TagPool         = "runlet:pool"
	TagRepo         = "runlet:repo"
	TagExpiresAt    = "runlet:expires-at"
	TagOwnerUserID  = "runlet:owner-userid"
)

type ManagedInstance struct {
	ID           string
	JobID        string
	Pool         string
	State        string
	LaunchTime   time.Time
	ExpiresAt    time.Time
	HasExpiresAt bool
}

type LaunchParams struct {
	LaunchTemplateID   string
	SubnetID           string
	ClientToken        string
	JobID              int64
	Pool               string
	Repo               string
	ExpiresAt          time.Time
	Spot               bool
	InstanceType       string
	StandardCPUCredits bool
}

type EC2Client struct {
	client *ec2.Client
}

func NewEC2Client(client *ec2.Client) *EC2Client {
	return &EC2Client{client: client}
}

func (c *EC2Client) ListManagedInstances(ctx context.Context) ([]ManagedInstance, error) {
	input := &ec2.DescribeInstancesInput{
		Filters: []ec2types.Filter{
			{
				Name:   aws.String("tag:" + TagManaged),
				Values: []string{TagManagedValue},
			},
			{
				Name:   aws.String("instance-state-name"),
				Values: []string{"pending", "running"},
			},
		},
	}

	paginator := ec2.NewDescribeInstancesPaginator(c.client, input)
	var instances []ManagedInstance
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("describe managed instances: %w", err)
		}
		for _, reservation := range page.Reservations {
			for _, inst := range reservation.Instances {
				instances = append(instances, parseManagedInstance(inst))
			}
		}
	}
	return instances, nil
}

func (c *EC2Client) LaunchInstance(ctx context.Context, p LaunchParams) (string, error) {
	input := buildRunInstancesInput(p)

	out, err := c.client.RunInstances(ctx, input)
	if err != nil {
		return "", err
	}
	if len(out.Instances) == 0 || aws.ToString(out.Instances[0].InstanceId) == "" {
		return "", errors.New("ec2 RunInstances returned no instance ID")
	}
	return aws.ToString(out.Instances[0].InstanceId), nil
}

func buildRunInstancesInput(p LaunchParams) *ec2.RunInstancesInput {
	tags := buildRunnerTags(p)
	input := &ec2.RunInstancesInput{
		MinCount:    aws.Int32(1),
		MaxCount:    aws.Int32(1),
		ClientToken: aws.String(p.ClientToken),
		LaunchTemplate: &ec2types.LaunchTemplateSpecification{
			LaunchTemplateId: aws.String(p.LaunchTemplateID),
			Version:          aws.String("$Default"),
		},
		SubnetId: aws.String(p.SubnetID),
		TagSpecifications: []ec2types.TagSpecification{
			{
				ResourceType: ec2types.ResourceTypeInstance,
				Tags:         tags,
			},
			{
				ResourceType: ec2types.ResourceTypeVolume,
				Tags:         tags,
			},
		},
	}

	if trimmedType := strings.TrimSpace(p.InstanceType); trimmedType != "" {
		input.InstanceType = ec2types.InstanceType(trimmedType)
	}

	if p.StandardCPUCredits {
		input.CreditSpecification = &ec2types.CreditSpecificationRequest{
			CpuCredits: aws.String("standard"),
		}
	}

	if p.Spot {
		input.InstanceMarketOptions = &ec2types.InstanceMarketOptionsRequest{
			MarketType: ec2types.MarketTypeSpot,
			SpotOptions: &ec2types.SpotMarketOptions{
				SpotInstanceType:             ec2types.SpotInstanceTypeOneTime,
				InstanceInterruptionBehavior: ec2types.InstanceInterruptionBehaviorTerminate,
			},
		}
	}

	return input
}

func (c *EC2Client) TerminateInstances(ctx context.Context, instanceIDs []string) error {
	if len(instanceIDs) == 0 {
		return nil
	}
	_, err := c.client.TerminateInstances(ctx, &ec2.TerminateInstancesInput{
		InstanceIds: instanceIDs,
	})
	if err != nil {
		return fmt.Errorf("terminate instances: %w", err)
	}
	return nil
}

func IsCapacityError(err error) bool {
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.ErrorCode() {
	case "InsufficientInstanceCapacity",
		"SpotMaxPriceTooLow",
		"MaxSpotInstanceCountExceeded",
		"InsufficientFreeAddressesInSubnet",
		"Unsupported":
		return true
	default:
		return false
	}
}

func buildRunnerTags(p LaunchParams) []ec2types.Tag {
	return []ec2types.Tag{
		{Key: aws.String("Name"), Value: aws.String(fmt.Sprintf("runlet-%s-%d", p.Pool, p.JobID))},
		{Key: aws.String(TagManaged), Value: aws.String(TagManagedValue)},
		{Key: aws.String(TagJobID), Value: aws.String(strconv.FormatInt(p.JobID, 10))},
		{Key: aws.String(TagPool), Value: aws.String(p.Pool)},
		{Key: aws.String(TagRepo), Value: aws.String(p.Repo)},
		{Key: aws.String(TagExpiresAt), Value: aws.String(strconv.FormatInt(p.ExpiresAt.Unix(), 10))},
	}
}

func parseManagedInstance(inst ec2types.Instance) ManagedInstance {
	item := ManagedInstance{
		ID:         aws.ToString(inst.InstanceId),
		LaunchTime: aws.ToTime(inst.LaunchTime),
	}
	if inst.State != nil {
		item.State = string(inst.State.Name)
	}
	for _, tag := range inst.Tags {
		key := aws.ToString(tag.Key)
		val := aws.ToString(tag.Value)
		switch key {
		case TagJobID:
			item.JobID = val
		case TagPool:
			item.Pool = val
		case TagExpiresAt:
			if unixSec, err := strconv.ParseInt(val, 10, 64); err == nil && unixSec > 0 {
				item.ExpiresAt = time.Unix(unixSec, 0).UTC()
				item.HasExpiresAt = true
			}
		}
	}
	return item
}
