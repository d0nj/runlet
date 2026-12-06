package awsclient

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/d0nj/runlet/internal/webhook"
)

const maxSQSVisibilitySeconds = 43200

type SQSClient struct {
	client *sqs.Client
}

func NewSQSClient(client *sqs.Client) *SQSClient {
	return &SQSClient{client: client}
}

func (c *SQSClient) EnqueueJob(ctx context.Context, queueURL string, job *webhook.JobRequest) error {
	body, err := json.Marshal(job)
	if err != nil {
		return fmt.Errorf("marshal job request: %w", err)
	}

	_, err = c.client.SendMessage(ctx, &sqs.SendMessageInput{
		QueueUrl:               aws.String(queueURL),
		MessageBody:            aws.String(string(body)),
		MessageGroupId:         aws.String(job.MessageGroupID()),
		MessageDeduplicationId: aws.String(job.DeduplicationID()),
	})
	if err != nil {
		return fmt.Errorf("enqueue job %d: %w", job.JobID, err)
	}
	return nil
}

func (c *SQSClient) ChangeVisibility(ctx context.Context, queueURL, receiptHandle string, timeout time.Duration) error {
	seconds := int32(timeout.Seconds())
	if seconds < 0 {
		seconds = 0
	}
	if seconds > maxSQSVisibilitySeconds {
		seconds = maxSQSVisibilitySeconds
	}

	_, err := c.client.ChangeMessageVisibility(ctx, &sqs.ChangeMessageVisibilityInput{
		QueueUrl:          aws.String(queueURL),
		ReceiptHandle:     aws.String(receiptHandle),
		VisibilityTimeout: seconds,
	})
	if err != nil {
		return fmt.Errorf("change sqs visibility: %w", err)
	}
	return nil
}
