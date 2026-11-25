package service

import "context"

type ServiceCardAssignmentInput struct {
	SubscriptionID int64
	APIKeyID       int64
	CardAccountID  int64
}

func (s *adminServiceImpl) AssignServiceCardKey(ctx context.Context, input *ServiceCardAssignmentInput) error {
	return nil
}
