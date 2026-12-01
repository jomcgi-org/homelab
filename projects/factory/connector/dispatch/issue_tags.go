package dispatch

import (
	"context"
	"encoding/json"

	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// factoryPageBase is the public factory page of an issue, by issue key.
const factoryPageBase = "https://jomcgi.dev/factory/issues/"

// issueTagsPayload names a merged issue and its pull request (HOME-965).
type issueTagsPayload struct {
	IssueID  int64  `json:"issueId"`
	IssueKey string `json:"issueKey"`
	Project  string `json:"project"`
	Repo     string `json:"repo"`
	PR       int    `json:"pr"`
}

// deliverIssueTags sets the Factory page field and one Area label on an
// issue whose pull request merged. It is a separate outbox item, so a
// failure here never holds or fails the move to Done. A project without the
// field or the Area group is skipped with a log line. An issue that already
// has an Area label keeps it. Both writes are idempotent, so a retry after a
// lost response is safe.
func (e *Engine) deliverIssueTags(ctx context.Context, it *store.OutboxItem) error {
	var p issueTagsPayload
	if err := json.Unmarshal(it.Payload, &p); err != nil {
		return e.st.OutboxAbandon(ctx, e.st.DB, it.ID, err.Error())
	}
	if err := e.guard(ctx); err != nil {
		return err
	}
	project, err := e.its.Project(ctx, p.Project)
	if err != nil {
		return e.tagsFailed(ctx, it, "read project", err)
	}
	var field *itsaplan.CustomField
	for i := range project.CustomFields {
		f := &project.CustomFields[i]
		if f.Name == itsaplan.FactoryPageField && f.FieldType == "url" {
			field = f
		}
	}
	if field == nil {
		e.log.InfoContext(ctx, "no Factory page field; page not set", "project", p.Project, "issue", p.IssueKey)
	} else {
		if err := e.guard(ctx); err != nil {
			return err
		}
		if err := e.its.SetIssueField(ctx, p.IssueID, field.ID, factoryPageBase+p.IssueKey); err != nil {
			return e.tagsFailed(ctx, it, "set Factory page", err)
		}
	}
	if err := e.addAreaLabel(ctx, p, project); err != nil {
		return e.tagsFailed(ctx, it, "add Area label", err)
	}
	return e.st.OutboxDelivered(ctx, e.st.DB, it.ID)
}

// addAreaLabel adds the Area label that the PR's changed lines choose,
// unless the issue already has a label from the Area group.
func (e *Engine) addAreaLabel(ctx context.Context, p issueTagsPayload, project *itsaplan.Project) error {
	var group *int64
	for i := range project.LabelGroups {
		if project.LabelGroups[i].Name == itsaplan.AreaGroup {
			group = &project.LabelGroups[i].ID
		}
	}
	if group == nil {
		e.log.InfoContext(ctx, "no Area label group; area not set", "project", p.Project, "issue", p.IssueKey)
		return nil
	}
	areas := map[int64]string{}
	byName := map[string]int64{}
	for _, l := range project.Labels {
		if l.GroupID != nil && *l.GroupID == *group {
			areas[l.ID] = l.Name
			byName[l.Name] = l.ID
		}
	}
	if err := e.guard(ctx); err != nil {
		return err
	}
	is, err := e.its.GetIssue(ctx, p.IssueID)
	if err != nil {
		return err
	}
	for _, id := range is.LabelIDs {
		if _, ok := areas[id]; ok {
			return nil // a person or an earlier try chose the area
		}
	}
	if e.gh == nil {
		return nil // delivery is off: no GitHub client to list the files
	}
	if err := e.guard(ctx); err != nil {
		return err
	}
	files, err := e.gh.PullRequestFiles(ctx, p.Repo, p.PR)
	if err != nil {
		return err
	}
	changed := make([]itsaplan.ChangedFile, 0, len(files))
	for _, f := range files {
		changed = append(changed, itsaplan.ChangedFile{Path: f.Path, Lines: f.Additions + f.Deletions})
	}
	area := itsaplan.ChooseArea(changed)
	id, ok := byName[area]
	if !ok {
		e.log.InfoContext(ctx, "no Area label for the changed files", "issue", p.IssueKey, "pr", p.PR, "area", area)
		return nil
	}
	if err := e.guard(ctx); err != nil {
		return err
	}
	return e.its.AddIssueLabels(ctx, p.Project, p.IssueID, id)
}

// tagsFailed abandons the item on an answer a retry cannot change and
// otherwise returns err for the outbox's backoff. It never touches the
// issue's state.
func (e *Engine) tagsFailed(ctx context.Context, it *store.OutboxItem, step string, err error) error {
	if fatal(err) {
		return err
	}
	if e.refused(ctx, it, err) {
		e.log.WarnContext(ctx, "issue tags abandoned", "outbox", it.ID, "step", step, "error", err)
		return e.st.OutboxAbandon(ctx, e.st.DB, it.ID, clip(step+": "+err.Error(), maxErrorText))
	}
	e.log.WarnContext(ctx, "issue tags failed; retrying", "outbox", it.ID, "step", step, "error", err)
	return err
}
