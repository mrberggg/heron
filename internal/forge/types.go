package forge

import (
	"fmt"
	"time"
)

type User struct {
	ID       int    `json:"id"`
	Username string `json:"username"`
}

type Pipeline struct {
	ID     int    `json:"id"`
	Status string `json:"status"`
	WebURL string `json:"web_url"`
}

type MergeRequest struct {
	IID                         int                   `json:"iid"`
	ProjectID                   int                   `json:"project_id"`
	Title                       string                `json:"title"`
	State                       string                `json:"state"`
	Author                      User                  `json:"author"`
	Draft                       bool                  `json:"draft"`
	WebURL                      string                `json:"web_url"`
	SourceBranch                string                `json:"source_branch"`
	TargetBranch                string                `json:"target_branch"`
	DetailedMergeStatus         string                `json:"detailed_merge_status"`
	HasConflicts                bool                  `json:"has_conflicts"`
	UpdatedAt                   time.Time             `json:"updated_at"`
	SHA                         string                `json:"sha"`
	References                  struct{ Full string } `json:"references"`
	HeadPipeline                *Pipeline             `json:"head_pipeline"`
	Reviewers                   []User                `json:"reviewers"`
	BlockingDiscussionsResolved bool                  `json:"blocking_discussions_resolved"`
	MergedAt                    *time.Time            `json:"merged_at"`
	MergeCommitSHA              string                `json:"merge_commit_sha"`
	SquashCommitSHA             string                `json:"squash_commit_sha"`
}

type Environment struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	// Tier is production, staging, testing, development or other.
	Tier string `json:"tier"`
}

type Deployment struct {
	ID int `json:"id"`
	// Status is created, running, success, failed, canceled, skipped or blocked.
	Status      string      `json:"status"`
	SHA         string      `json:"sha"`
	UpdatedAt   time.Time   `json:"updated_at"`
	Environment Environment `json:"environment"`
	Deployable  *struct {
		Pipeline *Pipeline `json:"pipeline"`
	} `json:"deployable"`
}

type Approvals struct {
	Approved          bool `json:"approved"`
	ApprovalsRequired int  `json:"approvals_required"`
	ApprovalsLeft     int  `json:"approvals_left"`
	ApprovedBy        []struct {
		User User `json:"user"`
	} `json:"approved_by"`
}

type Note struct {
	ID         int       `json:"id"`
	Body       string    `json:"body"`
	Author     User      `json:"author"`
	System     bool      `json:"system"`
	Resolvable bool      `json:"resolvable"`
	Resolved   bool      `json:"resolved"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	Position   *struct {
		NewPath string `json:"new_path"`
		NewLine int    `json:"new_line"`
	} `json:"position"`
}

type Discussion struct {
	ID    string `json:"id"`
	Notes []Note `json:"notes"`
}

type Event struct {
	ProjectID int    `json:"project_id"`
	TargetIID int    `json:"target_iid"`
	Target    string `json:"target_type"`
	Note      *struct {
		NoteableType string `json:"noteable_type"`
		NoteableIID  int    `json:"noteable_iid"`
	} `json:"note"`
}

type Job struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Stage  string `json:"stage"`
	Status string `json:"status"`
	WebURL string `json:"web_url"`
}

type NewMergeRequest struct {
	SourceBranch       string `json:"source_branch"`
	TargetBranch       string `json:"target_branch"`
	Title              string `json:"title"`
	Description        string `json:"description"`
	AssigneeID         int    `json:"assignee_id,omitempty"`
	RemoveSourceBranch bool   `json:"remove_source_branch"`
}

type StatusError struct {
	Forge string
	Code  int
	Body  string
}

// MRIID is the merge request an event is about, or 0 when it isn't about one.
func (e Event) MRIID() int {
	switch {
	case e.Note != nil && e.Note.NoteableType == "MergeRequest":
		return e.Note.NoteableIID
	case e.Target == "MergeRequest":
		return e.TargetIID
	}
	return 0
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s answered %d: %s", e.Forge, e.Code, e.Body)
}
