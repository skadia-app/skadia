package importer

import (
	"context"
	"fmt"
)

// SettleImportedGear settles the gear of an activity and its legs if their import
// ended between storing everything and this last step. It can run again at any
// time: the totals are calculated from the stored activities. An activity that
// another import has taken up again in the meantime is left to that one.
func (s *Service) SettleImportedGear(ctx context.Context, userID, activityID string) error {
	ids, err := s.DB.UnsettledImportGear(ctx, userID, activityID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.settleImportedGear(ctx, userID, id); err != nil {
			return fmt.Errorf("settle gear of import: %w", err)
		}
	}
	return nil
}

func (s *Service) settleImportedGear(ctx context.Context, userID, activityID string) error {
	// An import that is still at it holds this lock.
	unlock, err := s.acquirePostProcessLocks(ctx, activityID)
	if err != nil {
		return err
	}
	defer unlock()
	return s.DB.RecoverImportGear(ctx, userID, activityID)
}
