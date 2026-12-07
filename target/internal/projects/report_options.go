package projects

import "context"

type Category struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type InitialState struct {
	Status, Resolution, Visibility string
}

type ReportOptions struct {
	Project    Project
	Categories []Category
	Initial    InitialState
}

type ReportingReader interface {
	ReportOptions(context.Context, string, string) (ReportOptions, error)
}
