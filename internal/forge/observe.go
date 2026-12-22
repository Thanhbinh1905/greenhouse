package forge

import "context"

type CheckState struct {
	Name       string  `json:"name"`
	Status     string  `json:"status"`
	Conclusion *string `json:"conclusion"`
	Head       string  `json:"head"`
}

type checkObserverKey struct{}
type checkProgressObserverKey struct{}

type CheckProgress struct {
	Checks  []CheckState
	Running []string
	State   string
	Known   bool
}

func WithCheckObserver(ctx context.Context, observe func([]CheckState)) context.Context {
	return context.WithValue(ctx, checkObserverKey{}, observe)
}

func WithCheckProgressObserver(ctx context.Context, observe func(CheckProgress)) context.Context {
	return context.WithValue(ctx, checkProgressObserverKey{}, observe)
}
