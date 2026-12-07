package awsclient

import (
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/smithy-go"
)

func TestIsCapacityError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "insufficient capacity",
			err:  &smithy.GenericAPIError{Code: "InsufficientInstanceCapacity", Message: "no capacity"},
			want: true,
		},
		{
			name: "spot max price too low",
			err:  &smithy.GenericAPIError{Code: "SpotMaxPriceTooLow", Message: "price low"},
			want: true,
		},
		{
			name: "max spot count exceeded",
			err:  &smithy.GenericAPIError{Code: "MaxSpotInstanceCountExceeded", Message: "spot limit"},
			want: true,
		},
		{
			name: "insufficient subnet ips",
			err:  &smithy.GenericAPIError{Code: "InsufficientFreeAddressesInSubnet", Message: "no ips"},
			want: true,
		},
		{
			name: "unsupported",
			err:  &smithy.GenericAPIError{Code: "Unsupported", Message: "unsupported"},
			want: true,
		},
		{
			name: "unauthorized operation",
			err:  &smithy.GenericAPIError{Code: "UnauthorizedOperation", Message: "denied"},
			want: false,
		},
		{
			name: "non-api error",
			err:  errors.New("network timeout"),
			want: false,
		},
		{
			name: "nil error",
			err:  nil,
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsCapacityError(tc.err); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestParseManagedInstance(t *testing.T) {
	launchTime := time.Unix(1700000000, 0).UTC()
	inst := ec2types.Instance{
		InstanceId: aws.String("i-0abc123"),
		LaunchTime: aws.Time(launchTime),
		State:      &ec2types.InstanceState{Name: ec2types.InstanceStateNameRunning},
		Tags: []ec2types.Tag{
			{Key: aws.String(TagJobID), Value: aws.String("999")},
			{Key: aws.String(TagPool), Value: aws.String("runlet-arm64")},
			{Key: aws.String(TagExpiresAt), Value: aws.String("1700003600")},
		},
	}

	got := parseManagedInstance(inst)
	if got.ID != "i-0abc123" || got.JobID != "999" || got.Pool != "runlet-arm64" || got.State != "running" {
		t.Fatalf("unexpected parsed instance: %+v", got)
	}
	if !got.HasExpiresAt || !got.ExpiresAt.Equal(time.Unix(1700003600, 0).UTC()) {
		t.Fatalf("unexpected expiry: has=%v at=%v", got.HasExpiresAt, got.ExpiresAt)
	}
	if !got.LaunchTime.Equal(launchTime) {
		t.Fatalf("unexpected launch time: %v", got.LaunchTime)
	}
}

func TestBuildRunInstancesInput(t *testing.T) {
	base := LaunchParams{
		LaunchTemplateID: "lt-123",
		SubnetID:         "subnet-1",
		ClientToken:      "tok-1",
		JobID:            42,
		Pool:             "runlet-ubuntu-24.04-arm64",
		Repo:             "d0nj/runlet",
		ExpiresAt:        time.Unix(1700003600, 0).UTC(),
	}

	t.Run("defaults omit instance type, credit spec, and spot", func(t *testing.T) {
		input := buildRunInstancesInput(base)
		if input.InstanceType != "" {
			t.Fatalf("expected empty InstanceType, got %q", input.InstanceType)
		}
		if input.CreditSpecification != nil {
			t.Fatalf("expected nil CreditSpecification, got %+v", input.CreditSpecification)
		}
		if input.InstanceMarketOptions != nil {
			t.Fatalf("expected nil InstanceMarketOptions, got %+v", input.InstanceMarketOptions)
		}
	})

	t.Run("whitespace instance type ignored", func(t *testing.T) {
		p := base
		p.InstanceType = "   "
		input := buildRunInstancesInput(p)
		if input.InstanceType != "" {
			t.Fatalf("expected empty InstanceType, got %q", input.InstanceType)
		}
	})

	t.Run("sets instance type, standard cpu credits, and spot", func(t *testing.T) {
		p := base
		p.InstanceType = "t4g.medium"
		p.StandardCPUCredits = true
		p.Spot = true
		input := buildRunInstancesInput(p)
		if input.InstanceType != ec2types.InstanceType("t4g.medium") {
			t.Fatalf("got InstanceType %q, want t4g.medium", input.InstanceType)
		}
		if input.CreditSpecification == nil || aws.ToString(input.CreditSpecification.CpuCredits) != "standard" {
			t.Fatalf("unexpected CreditSpecification: %+v", input.CreditSpecification)
		}
		if input.InstanceMarketOptions == nil || input.InstanceMarketOptions.MarketType != ec2types.MarketTypeSpot {
			t.Fatalf("unexpected InstanceMarketOptions: %+v", input.InstanceMarketOptions)
		}
	})
}
