// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	jira "github.com/andygrunwald/go-jira"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/pluginapi/actions"

	"github.com/mattermost/mattermost-plugin-jira/server/utils/types"
)

const (
	actionGetIssue            = "get_issue"
	actionSearchIssues        = "search_issues"
	actionGetIssueComment     = "get_issue_comment"
	actionGetIssueTransitions = "get_issue_transitions"
	actionListProjects        = "list_projects"
	actionCreateIssue         = "create_issue"
	actionAddIssueComment     = "add_issue_comment"
	actionAttachPostToIssue   = "attach_post_to_issue"
	actionAssignIssue         = "assign_issue"
	actionUnassignIssue       = "unassign_issue"
	actionTransitionIssue     = "transition_issue"
	actionGetWebhookStatus    = "get_webhook_status"
	actionEnsureWebhook       = "ensure_webhook"

	readActionTimeoutSeconds  = 15
	writeActionTimeoutSeconds = 20
	setupActionTimeoutSeconds = 30
	// actionDeadlineMargin answers the caller before the server gives up on the call.
	actionDeadlineMargin = 2 * time.Second

	defaultSearchLimit   = 10
	maxSearchLimit       = 50
	defaultProjectsLimit = 50
	maxProjectsLimit     = 100
)

type busActionHandler func(p *Plugin, identity *actionIdentity, in actions.Fields) (actions.Fields, error)

type busActionDef struct {
	Descriptor model.ActionDescriptor
	// ServiceAccount allows falling back to the configured service user.
	ServiceAccount bool
	Handler        busActionHandler
}

func (d busActionDef) descriptor(trusted []string) model.ActionDescriptor {
	descriptor := d.Descriptor
	descriptor.Version = 1
	descriptor.AllowedCallers = trusted
	return descriptor
}

var (
	inInstanceURL = textField("instance_url", "Jira instance", "Base URL of the Jira instance. Defaults to the user's default Jira instance.")
	inIssueKey    = textField("issue_key", "Issue key", "Issue key, such as ABC-123.")
	inPostID      = idField("post_id", "Post", "Mattermost post to link. A reply is posted in its thread.")

	outIssueURL = textField("url", "URL", "Link to the issue in Jira.")
)

// issueResultFields is returned by every action that returns an issue. Unlike events, results
// carry the full description.
var issueResultFields = withFields(
	[]model.EventField{
		fieldInstanceURL,
		outIssueURL,
		textField("project_key", "Project key", "Key of the issue's project, such as ABC."),
		textField("project_name", "Project", "Name of the issue's project."),
		boolField("secured", "Secured", "True when the issue has a security level."),
		textField("security_level", "Security level", "Name of the issue's security level, when it has one."),
	},
	replaceFields(issueFields,
		textField("summary", "Summary", "Issue summary."),
		textareaField("description", "Description", "Issue description in Jira markup."),
		textField("labels", "Labels", "Comma-separated labels, cut after the last label that fits in 1024 characters."),
		textField("components", "Components", "Comma-separated component names, cut after the last one that fits in 1024 characters."),
		textField("fix_versions", "Fix versions", "Comma-separated fix version names, cut after the last one that fits in 1024 characters."),
	),
)

// commentResultFields is returned by every action that returns a comment. comment_id matches the
// one in comment events.
var commentResultFields = withFields(
	[]model.EventField{
		fieldInstanceURL,
		textField("issue_key", "Issue key", "Key of the commented issue."),
		textField("url", "URL", "Link to the comment in Jira."),
	},
	replaceFields(commentFields,
		textareaField("comment", "Comment", "Comment text in Jira markup."),
	),
	[]model.EventField{
		textField("created_at", "Created", "When the comment was created, in RFC 3339 format."),
		textField("updated_at", "Updated", "When the comment was last updated, in RFC 3339 format."),
	},
)

var webhookResultFields = []model.EventField{
	fieldInstanceURL,
	boolField("configured", "Configured", "True when Jira has a webhook pointing at this Mattermost server."),
	intField("webhook_id", "Webhook ID", "Jira ID of the webhook."),
	textField("webhook_name", "Webhook name", "Name of the webhook in Jira."),
	boolField("enabled", "Enabled", "True when the webhook is enabled."),
	boolField("secret_current", "Secret current", "True when the webhook URL holds the plugin's current secret."),
	textField("missing_events", "Missing events", "Comma-separated Jira webhook events the plugin needs that the webhook doesn't send."),
}

func replaceFields(base []model.EventField, overrides ...model.EventField) []model.EventField {
	out := slices.Clone(base)
	for _, override := range overrides {
		for i := range out {
			if out[i].Key == override.Key {
				out[i] = override
			}
		}
	}
	return out
}

// busActionDefs is a function rather than a variable because the handlers can reach the
// registration code, which would make a package-level table an initialization cycle.
func busActionDefs() []busActionDef {
	return []busActionDef{
		{
			Descriptor: model.ActionDescriptor{
				Type: actionGetIssue, Group: busGroupIssues, Label: "Get issue",
				Description:    "Fetch a Jira issue.",
				Fields:         []model.EventField{inInstanceURL, inIssueKey},
				Results:        issueResultFields,
				TimeoutSeconds: readActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).getIssueAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionSearchIssues, Group: busGroupIssues, Label: "Search issues",
				Description: "Search Jira issues with JQL.",
				Fields: []model.EventField{
					inInstanceURL,
					textField("jql", "JQL", "Jira Query Language search, such as project = ABC AND statusCategory != done."),
					intField("limit", "Limit", fmt.Sprintf("Most issues to return, from 1 to %d. Defaults to %d.", maxSearchLimit, defaultSearchLimit)),
				},
				Results: []model.EventField{
					fieldInstanceURL,
					textareaField("issues", "Issues", "One issue per line: key, status in brackets, then summary."),
					textField("issue_keys", "Issue keys", "Comma-separated issue keys, cut after the last one that fits in 1024 characters."),
					intField("count", "Count", "Number of issues returned."),
				},
				TimeoutSeconds: readActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).searchIssuesAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionGetIssueComment, Group: busGroupIssues, Label: "Get issue comment",
				Description: "Fetch a comment on a Jira issue.",
				Fields: []model.EventField{
					inInstanceURL, inIssueKey,
					intField("comment_id", "Comment ID", "Numeric Jira ID of the comment, as sent in comment events."),
				},
				Results:        commentResultFields,
				TimeoutSeconds: readActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).getIssueCommentAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionGetIssueTransitions, Group: busGroupIssues, Label: "Get issue transitions",
				Description:    "List the transitions available on a Jira issue.",
				Fields:         []model.EventField{inInstanceURL, inIssueKey},
				Results:        transitionResultFields,
				TimeoutSeconds: readActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).getIssueTransitionsAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionListProjects, Group: busGroupProjects, Label: "List projects",
				Description: "List the Jira projects the user can see.",
				Fields: []model.EventField{
					inInstanceURL,
					textField("query", "Query", "Only projects whose key or name contains this text."),
					intField("limit", "Limit", fmt.Sprintf("Most projects to return, from 1 to %d. Defaults to %d.", maxProjectsLimit, defaultProjectsLimit)),
				},
				Results: []model.EventField{
					fieldInstanceURL,
					textareaField("projects", "Projects", "One project per line: key, then name."),
					textField("project_keys", "Project keys", "Comma-separated project keys, cut after the last one that fits in 1024 characters."),
					intField("count", "Count", "Number of projects returned."),
				},
				TimeoutSeconds: readActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).listProjectsAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionCreateIssue, Group: busGroupIssues, Label: "Create issue",
				Description: "Create a Jira issue. With a post or channel, the issue links the post and the plugin posts it in the channel, as when creating an issue from a message.",
				Fields: []model.EventField{
					inInstanceURL,
					textField("project_key", "Project key", "Key of the project, such as ABC."),
					textField("issue_type", "Issue type", "Name of the issue type, such as Bug or Task."),
					textField("summary", "Summary", "Issue summary."),
					textareaField("description", "Description", "Issue description in Jira markup."),
					textField("priority", "Priority", "Name of the priority, such as High."),
					textField("labels", "Labels", "Labels, separated by commas or new lines. Jira labels can't contain spaces."),
					inPostID,
					idField("channel_id", "Channel", "Mattermost channel where the issue is posted, when no post is given."),
				},
				Results:        issueResultFields,
				Emits:          []string{eventIssueCreated, eventIssueAssigned, eventIssueLabeled},
				TimeoutSeconds: writeActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).createIssueAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionAddIssueComment, Group: busGroupIssues, Label: "Comment on issue",
				Description: "Add a comment to a Jira issue.",
				Fields: []model.EventField{
					inInstanceURL, inIssueKey,
					textareaField("comment", "Comment", "Comment text in Jira markup."),
				},
				Results:        commentResultFields,
				Emits:          []string{eventIssueCommentCreated},
				TimeoutSeconds: writeActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).addIssueCommentAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionAttachPostToIssue, Group: busGroupIssues, Label: "Attach message to issue",
				Description: "Add a Mattermost message, with its files, to a Jira issue as a comment, as the Attach to Jira Issue menu item does.",
				Fields: []model.EventField{
					inInstanceURL, inIssueKey,
					idField("post_id", "Post", "Mattermost post to attach. A reply is posted in its thread."),
				},
				Results:        commentResultFields,
				Emits:          []string{eventIssueCommentCreated},
				TimeoutSeconds: writeActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).attachPostToIssueAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionAssignIssue, Group: busGroupIssues, Label: "Assign issue",
				Description: "Assign a Jira issue, to a Jira user found by search or to a connected Mattermost user.",
				Fields: []model.EventField{
					inInstanceURL, inIssueKey,
					textField("assignee", "Assignee", fmt.Sprintf("Jira username, email or display name to search for, at least %d characters. Must match one assignable user.", MinUserSearchQueryLength)),
					idField("assignee_user_id", "Assignee (Mattermost)", "Mattermost user to assign, who must have connected this Jira instance. Use instead of assignee."),
				},
				Results:        issueResultFields,
				Emits:          []string{eventIssueAssigned},
				TimeoutSeconds: writeActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).assignIssueAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionUnassignIssue, Group: busGroupIssues, Label: "Unassign issue",
				Description:    "Remove the assignee of a Jira issue.",
				Fields:         []model.EventField{inInstanceURL, inIssueKey},
				Results:        issueResultFields,
				TimeoutSeconds: writeActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).unassignIssueAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionTransitionIssue, Group: busGroupIssues, Label: "Transition issue",
				Description: "Move a Jira issue to another status through one of its transitions.",
				Fields: []model.EventField{
					inInstanceURL, inIssueKey,
					textField("to_status", "To status", "Target status or transition name, as listed by get_issue_transitions. A unique prefix is enough."),
				},
				Results:        issueResultFields,
				Emits:          []string{eventIssueTransitioned, eventIssueResolved, eventIssueReopened},
				TimeoutSeconds: writeActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).transitionIssueAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionGetWebhookStatus, Group: busGroupSetup, Label: "Get webhook status",
				Description:    "Check the Jira webhook that sends this plugin issue and comment updates. Jira Cloud needs the Admin API Token and Admin Email settings.",
				Fields:         []model.EventField{inInstanceURL},
				Results:        webhookResultFields,
				TimeoutSeconds: setupActionTimeoutSeconds,
			},
			ServiceAccount: true,
			Handler:        (*Plugin).getWebhookStatusAction,
		},
		{
			Descriptor: model.ActionDescriptor{
				Type: actionEnsureWebhook, Group: busGroupSetup, Label: "Set up webhook",
				Description: "Create or repair the Jira webhook that sends this plugin issue and comment updates. Acts for a Mattermost system admin who connected the Jira instance; Jira Cloud also needs the Admin API Token and Admin Email settings.",
				Fields:      []model.EventField{inInstanceURL},
				Results: withFields(webhookResultFields, []model.EventField{
					boolField("created", "Created", "True when a webhook was created."),
					boolField("updated", "Updated", "True when an existing webhook was repaired."),
				}),
				TimeoutSeconds: setupActionTimeoutSeconds,
			},
			Handler: (*Plugin).ensureWebhookAction,
		},
	}
}

var transitionResultFields = []model.EventField{
	fieldInstanceURL,
	textField("issue_key", "Issue key", "Issue key, such as ABC-123."),
	textField("status", "Status", "Current status of the issue."),
	textareaField("transitions", "Transitions", "One transition per line: transition name, then the status it leads to."),
	textField("to_statuses", "To statuses", "Comma-separated statuses the issue can move to, cut after the last one that fits in 1024 characters."),
	intField("count", "Count", "Number of transitions."),
}

func busActionByType(actionType string) (busActionDef, bool) {
	for _, def := range busActionDefs() {
		if def.Descriptor.Type == actionType {
			return def, true
		}
	}
	return busActionDef{}, false
}

// OnActionCall serves the actions this plugin registered on the event bus.
func (p *Plugin) OnActionCall(c *plugin.Context, call *model.ActionCall) (*model.ActionResult, error) {
	if _, ok := busActionByType(call.Action); !ok {
		return nil, busError("OnActionCall", "unknown_action", http.StatusNotFound, call.Action)
	}
	if !p.getConfig().isEventBusTrustedPlugin(call.CallerPluginID) {
		return nil, busError("OnActionCall", "caller_not_trusted", http.StatusForbidden, call.CallerPluginID)
	}
	if p.client == nil {
		return nil, busError("OnActionCall", "not_ready", http.StatusServiceUnavailable, "")
	}
	return p.client.Actions.ServeActionCall(c, call)
}

type actionOutcome struct {
	out actions.Fields
	err error
}

func (p *Plugin) actionHandler(def busActionDef) actions.Handler {
	return func(actx *actions.Context, in actions.Fields) (actions.Fields, error) {
		where := def.Descriptor.Type
		if !p.getConfig().isEventBusTrustedPlugin(actx.CallerPluginID) {
			return nil, busError(where, "caller_not_trusted", http.StatusForbidden, actx.CallerPluginID)
		}

		// The Jira client can't be canceled, so the caller gets a timeout while the handler
		// finishes in the background.
		done := make(chan actionOutcome, 1)
		go func() {
			defer func() {
				if r := recover(); r != nil {
					p.client.Log.Error("Event bus action panicked", "action", where, "panic", fmt.Sprint(r))
					done <- actionOutcome{err: busError(where, "internal_error", http.StatusInternalServerError, "unexpected error")}
				}
			}()
			out, err := p.runAction(def, actx, in)
			done <- actionOutcome{out: out, err: err}
		}()

		select {
		case outcome := <-done:
			if outcome.err != nil {
				return nil, jiraAppError(where, outcome.err)
			}
			return p.clampActionResults(where, outcome.out), nil
		case <-time.After(actionDeadline(def.Descriptor.TimeoutSeconds)):
			return nil, busError(where, "timeout", http.StatusGatewayTimeout, "Jira did not answer in time")
		}
	}
}

func (p *Plugin) runAction(def busActionDef, actx *actions.Context, in actions.Fields) (actions.Fields, error) {
	identity, appErr := p.resolveActionIdentity(actx, def.ServiceAccount, strings.TrimSpace(in.Text("instance_url")))
	if appErr != nil {
		return nil, appErr
	}
	return def.Handler(p, identity, in)
}

// actionDeadline is the handler's own deadline, slightly under the declared timeout, because the
// server stops waiting at the timeout but can't cancel the handler.
func actionDeadline(timeoutSeconds int) time.Duration {
	timeout := time.Duration(timeoutSeconds) * time.Second
	if timeoutSeconds <= 0 {
		timeout = writeActionTimeoutSeconds * time.Second
	}
	return max(timeout-actionDeadlineMargin, time.Second)
}

// clampActionResults drops text values over the action limit, which would otherwise fail the
// whole call. Lists and long text are cut before this, so only unexpected values are dropped.
func (p *Plugin) clampActionResults(where string, out actions.Fields) actions.Fields {
	for key, value := range out {
		if value.Type.Normalize() == model.EventTypeText && utf8.RuneCountInString(value.Text) > model.ActionTextMaxRunes {
			delete(out, key)
			p.client.Log.Debug("Dropped an action result over the length limit", "action", where, "key", key)
		}
	}
	return out
}

func busError(where, reason string, status int, details string) *model.AppError {
	return model.NewAppError(where, "jira.event_bus."+reason, nil, details, status)
}

func invalidInput(where, details string) *model.AppError {
	return busError(where, "invalid_input", http.StatusBadRequest, details)
}

// jiraAppError maps a failure to an AppError that keeps Jira's status where callers can act on it.
// Errors without a status come from talking to Jira, so they are reported as a bad gateway.
func jiraAppError(where string, err error) *model.AppError {
	if appErr, ok := errors.AsType[*model.AppError](err); ok {
		return appErr
	}
	switch {
	case errors.Is(err, errWebhookSetupNoAdminToken), errors.Is(err, errWebhookSetupNotConnected):
		return busError(where, "not_configured", http.StatusServiceUnavailable, err.Error())
	}
	var coder StatusCoder
	if errors.As(err, &coder) {
		switch status := coder.StatusCode(); status {
		case http.StatusBadRequest:
			return busError(where, "invalid_input", status, err.Error())
		case http.StatusUnauthorized:
			return busError(where, "jira_unauthorized", status, err.Error())
		case http.StatusForbidden:
			return busError(where, "forbidden", status, err.Error())
		case http.StatusNotFound:
			return busError(where, "not_found", status, err.Error())
		}
	}
	return busError(where, "jira_error", http.StatusBadGateway, err.Error())
}

func requiredText(where string, in actions.Fields, key string) (string, *model.AppError) {
	value := strings.TrimSpace(in.Text(key))
	if value == "" {
		return "", invalidInput(where, key+" is required")
	}
	return value, nil
}

func requiredIssueKey(where string, in actions.Fields) (string, *model.AppError) {
	key, appErr := requiredText(where, in, "issue_key")
	if appErr != nil {
		return "", appErr
	}
	if strings.ContainsAny(key, "/?#") {
		return "", invalidInput(where, "issue_key is not a valid issue key")
	}
	return strings.ToUpper(key), nil
}

func limitInput(where string, in actions.Fields, key string, defaultLimit, maxLimit int) (int, *model.AppError) {
	if !in.Has(key) {
		return defaultLimit, nil
	}
	limit := in.Int(key)
	if limit < 1 || limit > int64(maxLimit) {
		return 0, invalidInput(where, fmt.Sprintf("%s must be between 1 and %d", key, maxLimit))
	}
	return int(limit), nil
}

func parseListInput(value string) []string {
	var items []string
	for _, item := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == '\n' }) {
		item = strings.TrimSpace(item)
		if item != "" && !slices.Contains(items, item) {
			items = append(items, item)
		}
	}
	return items
}

// lines joins one entry per line.
func lines(entries []string) string {
	return strings.Join(entries, "\n")
}

// secretsHidden reports whether the service account must not see secured issues and restricted
// comments, which the plugin is configured not to share.
func (p *Plugin) secretsHidden(identity *actionIdentity) bool {
	return identity.viaServiceAccount && p.getConfig().SecurityLevelEmptyForJiraSubscriptions
}

// loadActionIssue fetches an issue, refusing secured ones for the service account.
func (p *Plugin) loadActionIssue(where string, identity *actionIdentity, issueKey string) (*jira.Issue, error) {
	issue, err := identity.client.GetIssue(issueKey, nil)
	if err != nil {
		return nil, err
	}
	if p.secretsHidden(identity) && issueIsSecured(issue) {
		return nil, busError(where, "forbidden", http.StatusForbidden, "the service user can't access issues with a security level")
	}
	return issue, nil
}

// checkServiceAccountIssue refuses writes to secured issues through the service account.
func (p *Plugin) checkServiceAccountIssue(where string, identity *actionIdentity, issueKey string) error {
	if !p.secretsHidden(identity) {
		return nil
	}
	_, err := p.loadActionIssue(where, identity, issueKey)
	return err
}

func (p *Plugin) newActionUserResolver(identity *actionIdentity) *jiraUserResolver {
	return &jiraUserResolver{p: p, instanceID: identity.instance.GetID(), ids: map[string]string{}}
}

func issueResults(identity *actionIdentity, issue *jira.Issue, users *jiraUserResolver) actions.Fields {
	if issue.Fields == nil {
		issue.Fields = &jira.IssueFields{}
	}
	fields := issueValues(issue, model.ActionTextMaxRunes, users)
	if description := strings.TrimSpace(issue.Fields.Description); description != "" {
		fields["description"] = actions.Textarea(description)
	}

	baseURL := strings.TrimRight(identity.instance.GetJiraBaseURL(), "/")
	fields["instance_url"] = actions.Text(identity.instance.GetID().String())
	fields["url"] = actions.Text(baseURL + "/browse/" + issue.Key)
	setText(fields, "project_key", issue.Fields.Project.Key)
	setText(fields, "project_name", issue.Fields.Project.Name)
	secured := issueIsSecured(issue)
	fields["secured"] = actions.Bool(secured)
	if secured {
		setText(fields, "security_level", issueSecurityLevelName(issue))
	}
	return fields
}

func commentResults(identity *actionIdentity, issueKey string, comment *jira.Comment, users *jiraUserResolver) actions.Fields {
	fields := commentEventFields(comment, true, users)
	if body := strings.TrimSpace(comment.Body); body != "" {
		fields["comment"] = actions.Textarea(body)
	}
	fields["instance_url"] = actions.Text(identity.instance.GetID().String())
	fields["issue_key"] = actions.Text(issueKey)
	if comment.ID != "" {
		fields["url"] = actions.Text(fmt.Sprintf("%s/browse/%s?focusedCommentId=%s",
			strings.TrimRight(identity.instance.GetJiraBaseURL(), "/"), issueKey, comment.ID))
	}
	setTime(fields, "created_at", parseJiraTime(comment.Created))
	setTime(fields, "updated_at", parseJiraTime(comment.Updated))
	return fields
}

// parseJiraTime parses the timestamps Jira sends as strings, such as comment times.
func parseJiraTime(value string) time.Time {
	for _, layout := range []string{"2006-01-02T15:04:05.000-0700", time.RFC3339Nano} {
		if t, err := time.Parse(layout, value); err == nil {
			return t
		}
	}
	return time.Time{}
}

// reloadIssueResults returns an issue as changed by an action.
func (p *Plugin) reloadIssueResults(identity *actionIdentity, issueKey string) (actions.Fields, error) {
	issue, err := identity.client.GetIssue(issueKey, nil)
	if err != nil {
		return nil, err
	}
	return issueResults(identity, issue, p.newActionUserResolver(identity)), nil
}

// teamNameForChannel returns the team name used in post permalinks, or a redirect for direct and
// group messages.
func (p *Plugin) teamNameForChannel(channelID string) string {
	channel, err := p.client.Channel.Get(channelID)
	if err == nil && channel.TeamId != "" {
		if team, teamErr := p.client.Team.Get(channel.TeamId); teamErr == nil {
			return team.Name
		}
	}
	return "_redirect"
}

func (p *Plugin) getIssueAction(identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	issueKey, appErr := requiredIssueKey(actionGetIssue, in)
	if appErr != nil {
		return nil, appErr
	}
	issue, err := p.loadActionIssue(actionGetIssue, identity, issueKey)
	if err != nil {
		return nil, err
	}
	return issueResults(identity, issue, p.newActionUserResolver(identity)), nil
}

func (p *Plugin) searchIssuesAction(identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionSearchIssues
	jql, appErr := requiredText(where, in, "jql")
	if appErr != nil {
		return nil, appErr
	}
	limit, appErr := limitInput(where, in, "limit", defaultSearchLimit, maxSearchLimit)
	if appErr != nil {
		return nil, appErr
	}

	found, err := identity.client.SearchIssues(jql, &jira.SearchOptions{
		MaxResults: limit,
		Fields:     []string{"summary", "status", securityLevelField},
	})
	if err != nil {
		return nil, err
	}

	var entries, keys []string
	for i := range found {
		issue := &found[i]
		if issue.Fields == nil || (p.secretsHidden(identity) && issueIsSecured(issue)) {
			continue
		}
		status := ""
		if issue.Fields.Status != nil {
			status = issue.Fields.Status.Name
		}
		entries = append(entries, fmt.Sprintf("%s [%s] %s", issue.Key, status, strings.TrimSpace(issue.Fields.Summary)))
		keys = append(keys, issue.Key)
	}

	out := actions.Fields{
		"instance_url": actions.Text(identity.instance.GetID().String()),
		"count":        actions.Int(int64(len(entries))),
	}
	if len(entries) > 0 {
		out["issues"] = actions.Textarea(lines(entries))
		out["issue_keys"] = actions.Text(joinWhole(keys, model.ActionTextMaxRunes))
	}
	return out, nil
}

func (p *Plugin) getIssueCommentAction(identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionGetIssueComment
	issueKey, appErr := requiredIssueKey(where, in)
	if appErr != nil {
		return nil, appErr
	}
	commentID := in.Int("comment_id")
	if commentID <= 0 {
		return nil, invalidInput(where, "comment_id is required")
	}
	if err := p.checkServiceAccountIssue(where, identity, issueKey); err != nil {
		return nil, err
	}
	comment, err := identity.client.GetComment(issueKey, strconv.FormatInt(commentID, 10))
	if err != nil {
		return nil, err
	}
	if p.secretsHidden(identity) && comment.Visibility.Value != "" {
		return nil, busError(where, "forbidden", http.StatusForbidden, "the service user can't access restricted comments")
	}
	return commentResults(identity, issueKey, comment, p.newActionUserResolver(identity)), nil
}

func (p *Plugin) getIssueTransitionsAction(identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionGetIssueTransitions
	issueKey, appErr := requiredIssueKey(where, in)
	if appErr != nil {
		return nil, appErr
	}
	issue, err := p.loadActionIssue(where, identity, issueKey)
	if err != nil {
		return nil, err
	}
	transitions, err := identity.client.GetTransitions(issueKey)
	if err != nil {
		return nil, err
	}

	var entries, statuses []string
	for _, transition := range transitions {
		entries = append(entries, fmt.Sprintf("%s: %s", transition.Name, transition.To.Name))
		if !slices.Contains(statuses, transition.To.Name) {
			statuses = append(statuses, transition.To.Name)
		}
	}
	out := actions.Fields{
		"instance_url": actions.Text(identity.instance.GetID().String()),
		"issue_key":    actions.Text(issue.Key),
		"count":        actions.Int(int64(len(transitions))),
	}
	if issue.Fields != nil && issue.Fields.Status != nil {
		setText(out, "status", issue.Fields.Status.Name)
	}
	if len(entries) > 0 {
		out["transitions"] = actions.Textarea(lines(entries))
		setText(out, "to_statuses", joinWhole(statuses, model.ActionTextMaxRunes))
	}
	return out, nil
}

func (p *Plugin) listProjectsAction(identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	limit, appErr := limitInput(actionListProjects, in, "limit", defaultProjectsLimit, maxProjectsLimit)
	if appErr != nil {
		return nil, appErr
	}
	projects, err := identity.client.ListProjects(strings.TrimSpace(in.Text("query")), limit, false)
	if err != nil {
		return nil, err
	}
	if len(projects) > limit {
		projects = projects[:limit]
	}

	var entries, keys []string
	for _, project := range projects {
		entries = append(entries, fmt.Sprintf("%s: %s", project.Key, project.Name))
		keys = append(keys, project.Key)
	}
	out := actions.Fields{
		"instance_url": actions.Text(identity.instance.GetID().String()),
		"count":        actions.Int(int64(len(projects))),
	}
	if len(entries) > 0 {
		out["projects"] = actions.Textarea(lines(entries))
		out["project_keys"] = actions.Text(joinWhole(keys, model.ActionTextMaxRunes))
	}
	return out, nil
}

func (p *Plugin) createIssueAction(identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionCreateIssue
	projectKey, appErr := requiredText(where, in, "project_key")
	if appErr != nil {
		return nil, appErr
	}
	issueType, appErr := requiredText(where, in, "issue_type")
	if appErr != nil {
		return nil, appErr
	}
	summary, appErr := requiredText(where, in, "summary")
	if appErr != nil {
		return nil, appErr
	}

	fields := jira.IssueFields{
		Project:     jira.Project{Key: strings.ToUpper(projectKey)},
		Type:        jira.IssueType{Name: issueType},
		Summary:     summary,
		Description: strings.TrimSpace(in.Textarea("description")),
		Labels:      parseListInput(in.Text("labels")),
	}
	for _, label := range fields.Labels {
		if strings.ContainsFunc(label, func(r rune) bool { return r == ' ' || r == '\t' }) {
			return nil, invalidInput(where, "labels can't contain spaces: "+label)
		}
	}
	if priority := strings.TrimSpace(in.Text("priority")); priority != "" {
		fields.Priority = &jira.Priority{Name: priority}
	}

	postID := in.Text("post_id")
	channelID := in.Text("channel_id")
	if postID == "" && channelID == "" {
		created, err := identity.client.CreateIssue(&jira.Issue{Fields: &fields})
		if err != nil {
			return nil, err
		}
		issue, err := identity.client.GetIssue(created.Key, nil)
		if err != nil {
			p.markCreatedIssue(identity.instance.GetID(), created.Key, &fields)
			return nil, err
		}
		p.markCreatedIssue(identity.instance.GetID(), issue.Key, issue.Fields)
		return issueResults(identity, issue, p.newActionUserResolver(identity)), nil
	}

	if appErr = p.checkActingUserCanPost(where, identity, postID, channelID); appErr != nil {
		return nil, appErr
	}
	teamChannelID := channelID
	if postID != "" {
		post, err := p.client.Post.GetPost(postID)
		if err != nil || post == nil {
			return nil, busError(where, "not_found", http.StatusNotFound, "post not found")
		}
		teamChannelID = post.ChannelId
	}
	created, status, err := p.CreateIssue(&InCreateIssue{
		mattermostUserID: identity.userID,
		InstanceID:       identity.instance.GetID(),
		PostID:           postID,
		ChannelID:        channelID,
		CurrentTeam:      p.teamNameForChannel(teamChannelID),
		Fields:           fields,
	})
	if err != nil {
		if strings.Contains(err.Error(), "can not be created via API") {
			return nil, invalidInput(where, err.Error())
		}
		return nil, sharedOperationError(where, status, err)
	}
	p.markCreatedIssue(identity.instance.GetID(), created.Key, created.Fields)
	return issueResults(identity, created, p.newActionUserResolver(identity)), nil
}

// sharedOperationError keeps the client errors the shared HTTP handlers return, and otherwise
// looks for Jira's status in the wrapped error.
func sharedOperationError(where string, status int, err error) error {
	switch status {
	case http.StatusBadRequest:
		return invalidInput(where, err.Error())
	case http.StatusForbidden:
		return busError(where, "forbidden", status, err.Error())
	case http.StatusNotFound:
		return busError(where, "not_found", status, err.Error())
	}
	return err
}

func (p *Plugin) addIssueCommentAction(identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionAddIssueComment
	issueKey, appErr := requiredIssueKey(where, in)
	if appErr != nil {
		return nil, appErr
	}
	body := strings.TrimSpace(in.Textarea("comment"))
	if body == "" {
		return nil, invalidInput(where, "comment is required")
	}
	if err := p.checkServiceAccountIssue(where, identity, issueKey); err != nil {
		return nil, err
	}

	added, err := identity.client.AddComment(issueKey, &jira.Comment{Body: body})
	if err != nil {
		if isCommentPermissionError(err) {
			return nil, busError(where, "forbidden", http.StatusForbidden, err.Error())
		}
		return nil, err
	}
	p.markAutomation(identity.instance.GetID(), commentOrigin(added.ID), eventIssueCommentCreated)
	return commentResults(identity, issueKey, added, p.newActionUserResolver(identity)), nil
}

func (p *Plugin) attachPostToIssueAction(identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionAttachPostToIssue
	issueKey, appErr := requiredIssueKey(where, in)
	if appErr != nil {
		return nil, appErr
	}
	postID, appErr := requiredText(where, in, "post_id")
	if appErr != nil {
		return nil, appErr
	}
	if appErr = p.checkActingUserCanPost(where, identity, postID, ""); appErr != nil {
		return nil, appErr
	}
	if err := p.checkServiceAccountIssue(where, identity, issueKey); err != nil {
		return nil, err
	}
	post, err := p.client.Post.GetPost(postID)
	if err != nil || post == nil {
		return nil, busError(where, "not_found", http.StatusNotFound, "post not found")
	}

	added, status, err := p.AttachCommentToIssue(&InAttachCommentToIssue{
		mattermostUserID: identity.userID,
		InstanceID:       identity.instance.GetID(),
		PostID:           postID,
		CurrentTeam:      p.teamNameForChannel(post.ChannelId),
		IssueKey:         issueKey,
	})
	if err != nil {
		return nil, sharedOperationError(where, status, err)
	}
	p.markAutomation(identity.instance.GetID(), commentOrigin(added.ID), eventIssueCommentCreated)
	return commentResults(identity, issueKey, added, p.newActionUserResolver(identity)), nil
}

func (p *Plugin) assignIssueAction(identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionAssignIssue
	issueKey, appErr := requiredIssueKey(where, in)
	if appErr != nil {
		return nil, appErr
	}
	search := strings.TrimSpace(in.Text("assignee"))
	assigneeUserID := in.Text("assignee_user_id")
	if (search == "") == (assigneeUserID == "") {
		return nil, invalidInput(where, "give either assignee or assignee_user_id")
	}

	var assignee *jira.User
	if assigneeUserID != "" {
		connection, err := p.userStore.LoadConnection(identity.instance.GetID(), types.ID(assigneeUserID))
		if err != nil || connection == nil || connection.JiraAccountID() == "" {
			return nil, invalidInput(where, "assignee_user_id has not connected this Jira instance")
		}
		user := connection.User
		assignee = &user
	} else if utf8.RuneCountInString(search) < MinUserSearchQueryLength {
		return nil, invalidInput(where, fmt.Sprintf("assignee must have at least %d characters", MinUserSearchQueryLength))
	}

	if err := p.checkServiceAccountIssue(where, identity, issueKey); err != nil {
		return nil, err
	}
	assigned, err := assignIssueWithClient(identity.client, issueKey, search, assignee)
	if err != nil {
		return nil, err
	}
	p.markAutomation(identity.instance.GetID(), assigneeOrigin(issueKey, jiraUserID(assigned)), eventIssueAssigned)
	return p.reloadIssueResults(identity, issueKey)
}

func (p *Plugin) unassignIssueAction(identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionUnassignIssue
	issueKey, appErr := requiredIssueKey(where, in)
	if appErr != nil {
		return nil, appErr
	}
	if _, err := p.loadActionIssue(where, identity, issueKey); err != nil {
		return nil, err
	}
	if err := identity.client.UpdateAssignee(issueKey, &jira.User{}); err != nil {
		return nil, err
	}
	return p.reloadIssueResults(identity, issueKey)
}

func (p *Plugin) transitionIssueAction(identity *actionIdentity, in actions.Fields) (actions.Fields, error) {
	const where = actionTransitionIssue
	issueKey, appErr := requiredIssueKey(where, in)
	if appErr != nil {
		return nil, appErr
	}
	toStatus, appErr := requiredText(where, in, "to_status")
	if appErr != nil {
		return nil, appErr
	}
	if err := p.checkServiceAccountIssue(where, identity, issueKey); err != nil {
		return nil, err
	}
	if _, err := transitionIssueWithClient(identity.client, issueKey, toStatus); err != nil {
		return nil, err
	}
	p.markAutomation(identity.instance.GetID(), issueOrigin(issueKey), eventIssueTransitioned, eventIssueResolved, eventIssueReopened)
	return p.reloadIssueResults(identity, issueKey)
}

func webhookResults(identity *actionIdentity, status webhookStatus) actions.Fields {
	out := actions.Fields{
		"instance_url":   actions.Text(identity.instance.GetID().String()),
		"configured":     actions.Bool(status.Configured),
		"enabled":        actions.Bool(status.Enabled),
		"secret_current": actions.Bool(status.SecretCurrent),
	}
	if status.ID > 0 {
		out["webhook_id"] = actions.Int(status.ID)
	}
	setText(out, "webhook_name", excerpt(status.Name, model.ActionTextMaxRunes))
	missing := status.MissingEvents
	if !status.Configured {
		missing = requiredWebhookEvents
	}
	setText(out, "missing_events", strings.Join(missing, ", "))
	return out
}

func (p *Plugin) getWebhookStatusAction(identity *actionIdentity, _ actions.Fields) (actions.Fields, error) {
	setup, err := p.newWebhookSetup(identity.instance, identity.client)
	if err != nil {
		return nil, err
	}
	status, err := setup.status()
	if err != nil {
		return nil, err
	}
	return webhookResults(identity, status), nil
}

func (p *Plugin) ensureWebhookAction(identity *actionIdentity, _ actions.Fields) (actions.Fields, error) {
	const where = actionEnsureWebhook
	if !p.client.User.HasPermissionTo(identity.userID.String(), model.PermissionManageSystem) {
		return nil, busError(where, "forbidden", http.StatusForbidden, "only a system admin can set up the Jira webhook")
	}
	setup, err := p.newWebhookSetup(identity.instance, identity.client)
	if err != nil {
		return nil, err
	}
	status, created, updated, err := setup.ensure()
	if err != nil {
		return nil, err
	}
	out := webhookResults(identity, status)
	out["created"] = actions.Bool(created)
	out["updated"] = actions.Bool(updated)
	return out, nil
}
