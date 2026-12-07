package issues

import "context"

// IssueDuplicateDraft resolves one issue in favor of a distinct original.
type IssueDuplicateDraft struct {
	IssueID, OriginalID string
	Revision            int64
}

type IssueDuplicateWriter interface {
	ResolveDuplicate(ctx context.Context, actor string, draft IssueDuplicateDraft) (IssueLifecycleWriteResult, error)
}
