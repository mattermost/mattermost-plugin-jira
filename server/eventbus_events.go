// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	jira "github.com/andygrunwald/go-jira"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi/events"

	"github.com/mattermost/mattermost-plugin-jira/server/utils/types"
)

const (
	busGroupIssues        = "issues"
	busGroupProjects      = "projects"
	busGroupAccounts      = "accounts"
	busGroupSubscriptions = "subscriptions"
	busGroupSetup         = "setup"

	eventIssueCreated         = "issue_created"
	eventIssueDeleted         = "issue_deleted"
	eventIssueTransitioned    = "issue_transitioned"
	eventIssueResolved        = "issue_resolved"
	eventIssueReopened        = "issue_reopened"
	eventIssueAssigned        = "issue_assigned"
	eventIssueLabeled         = "issue_labeled"
	eventIssuePriorityChanged = "issue_priority_changed"
	eventIssueCommentCreated  = "issue_comment_created"
	eventIssueCommentUpdated  = "issue_comment_updated"
	eventIssueCommentDeleted  = "issue_comment_deleted"
	eventAccountConnected     = "account_connected"
	eventAccountDisconnected  = "account_disconnected"
	eventSubscriptionCreated  = "subscription_created"
	eventSubscriptionUpdated  = "subscription_updated"
	eventSubscriptionDeleted  = "subscription_deleted"
)

var eventBusGroups = []model.EventGroup{
	{Name: busGroupIssues, Label: "Issues"},
	{Name: busGroupProjects, Label: "Projects"},
	{Name: busGroupAccounts, Label: "Accounts"},
	{Name: busGroupSubscriptions, Label: "Channel subscriptions"},
	{Name: busGroupSetup, Label: "Setup"},
}

// usedEventBusGroups returns the groups that hold at least one registered event or action.
func usedEventBusGroups(withActions bool) []model.EventGroup {
	used := map[string]bool{}
	for _, def := range busEvents {
		used[def.Group] = true
	}
	if withActions {
		for _, def := range busActionDefs() {
			used[def.Descriptor.Group] = true
		}
	}
	var groups []model.EventGroup
	for _, group := range eventBusGroups {
		if used[group.Name] {
			groups = append(groups, group)
		}
	}
	return groups
}

func textField(key, label, description string) model.EventField {
	return model.EventField{Key: key, Label: label, Type: model.EventTypeText, Description: description}
}

func intField(key, label, description string) model.EventField {
	return model.EventField{Key: key, Label: label, Type: model.EventTypeInt, Description: description}
}

func boolField(key, label, description string) model.EventField {
	return model.EventField{Key: key, Label: label, Type: model.EventTypeBool, Description: description}
}

func textareaField(key, label, description string) model.EventField {
	return model.EventField{Key: key, Label: label, Type: model.EventTypeTextarea, Description: description}
}

func idField(key, label, description string) model.EventField {
	return model.EventField{Key: key, Label: label, Type: model.EventTypeText, Format: model.EventFieldFormatID, Description: description}
}

var fieldInstanceURL = textField("instance_url", "Jira instance", "Base URL of the Jira instance, as listed by /jira instance list.")

// webhookFields are added to every event that comes from a Jira webhook.
var webhookFields = []model.EventField{
	fieldInstanceURL,
	textField("project_key", "Project key", "Key of the issue's project, such as ABC."),
	intField("project_id", "Project ID", "Numeric Jira ID of the issue's project."),
	textField("project_name", "Project", "Name of the issue's project."),
	textField("project_url", "Project URL", "Link to the project in Jira."),
	textField("url", "URL", "Link to the issue in Jira; omitted when longer than 128 characters."),
	boolField("secured", "Secured", "True when the issue has a security level. Secured issues are only sent when the Jira plugin is configured to share them."),
	textField("security_level", "Security level", "Name of the issue's security level, when it has one and Jira sent the name."),
	textField("actor_jira_id", "Actor", "Jira account ID (Cloud) or username (Server and Data Center) of the user who made the change."),
	textField("actor_name", "Actor name", "Display name of the Jira user who made the change."),
	idField("actor_user_id", "Actor (Mattermost)", "Mattermost user connected to the actor's Jira account, when known."),
	boolField("actor_is_app", "Actor is an app", "True when the change was made by a Jira app account, such as Jira Automation."),
	boolField("from_automation", "From automation", "True when a Jira plugin action made this change in the last few minutes."),
	textField("timestamp", "Time", "When Jira sent the event, in RFC 3339 format."),
	textField("delivery_id", "Delivery ID", "Jira webhook delivery ID, for deduplication. Sent by Jira Cloud only."),
}

// issueFields describe the issue on every issue and comment event. Event text is capped at 128
// characters, so automations that need the full text fetch it with get_issue.
var issueFields = []model.EventField{
	textField("issue_key", "Issue key", "Issue key, such as ABC-123."),
	intField("issue_id", "Issue ID", "Numeric Jira ID of the issue."),
	textField("issue_type", "Issue type", "Name of the issue type, such as Bug or Story."),
	textField("summary", "Summary", "Issue summary, shortened with … past 128 characters."),
	textField("description", "Description", "Start of the issue description in Jira markup, shortened with … past 128 characters. Omitted when the Jira plugin hides descriptions. Use get_issue for the full text."),
	textField("status", "Status", "Name of the issue's status, such as In Progress."),
	textField("status_category", "Status category", "Category of the issue's status: new, indeterminate or done."),
	textField("priority", "Priority", "Name of the issue's priority, when set."),
	textField("resolution", "Resolution", "Name of the issue's resolution; omitted while unresolved."),
	textField("labels", "Labels", "Comma-separated labels, cut after the last label that fits in 128 characters."),
	textField("components", "Components", "Comma-separated component names, cut after the last one that fits in 128 characters."),
	textField("fix_versions", "Fix versions", "Comma-separated fix version names, cut after the last one that fits in 128 characters."),
	textField("assignee_jira_id", "Assignee", "Jira account ID (Cloud) or username (Server and Data Center) of the assignee; omitted when unassigned."),
	textField("assignee_name", "Assignee name", "Display name of the assignee."),
	idField("assignee_user_id", "Assignee (Mattermost)", "Mattermost user connected to the assignee's Jira account, when known."),
	textField("reporter_jira_id", "Reporter", "Jira account ID (Cloud) or username (Server and Data Center) of the reporter."),
	textField("reporter_name", "Reporter name", "Display name of the reporter."),
	idField("reporter_user_id", "Reporter (Mattermost)", "Mattermost user connected to the reporter's Jira account, when known."),
	textField("parent_key", "Parent", "Key of the parent issue, for subtasks and child issues."),
	textField("due_date", "Due date", "Due date in YYYY-MM-DD format, when set."),
	textField("created_at", "Created", "When the issue was created, in RFC 3339 format."),
	textField("updated_at", "Updated", "When the issue was last updated, in RFC 3339 format."),
}

// commentFields describe the comment on every comment event.
var commentFields = []model.EventField{
	intField("comment_id", "Comment ID", "Numeric Jira ID of the comment; fetch it with get_issue_comment."),
	textField("comment", "Comment", "Start of the comment in Jira markup, shortened with … past 128 characters. Omitted when the Jira plugin hides comments."),
	textField("comment_author_jira_id", "Comment author", "Jira account ID (Cloud) or username (Server and Data Center) of the comment author."),
	textField("comment_author_name", "Comment author name", "Display name of the comment author."),
	idField("comment_author_user_id", "Comment author (Mattermost)", "Mattermost user connected to the comment author's Jira account, when known."),
	textField("comment_visibility", "Comment visibility", "Group or project role the comment is restricted to; omitted when everyone who can see the issue can see it. Restricted comments are only sent when the Jira plugin is configured to share secured content."),
}

func withFields(lists ...[]model.EventField) []model.EventField {
	var fields []model.EventField
	for _, list := range lists {
		fields = append(fields, list...)
	}
	return fields
}

var subscriptionFields = []model.EventField{
	textField("subscription_id", "Subscription ID", "ID of the channel subscription."),
	textField("subscription_name", "Subscription", "Name of the channel subscription."),
	idField("channel_id", "Channel", "Channel the subscription posts to."),
	idField("team_id", "Team", "Team of the channel, unless it is a direct or group message."),
	fieldInstanceURL,
	textField("projects", "Projects", "Comma-separated project keys the subscription filters on, cut after the last one that fits in 128 characters."),
	textField("issue_types", "Issue types", "Comma-separated issue type IDs the subscription filters on, cut after the last one that fits in 128 characters."),
	textField("events", "Events", "Comma-separated Jira plugin event filters, such as event_created or event_updated_status, cut after the last one that fits in 128 characters."),
	idField("changed_by_user_id", "Changed by", "Mattermost user who made the change."),
}

type busEventDef struct {
	Name        string
	Group       string
	Label       string
	Description string
	// Webhook events carry webhookFields.
	Webhook bool
	// Restricted events may reveal secured Jira content, so they are only visible to trusted
	// plugins while the Jira plugin shares secured content.
	Restricted bool
	Fields     []model.EventField
}

func (d busEventDef) descriptor(privateContent bool, trusted []string) model.EventDescriptor {
	fields := append([]model.EventField{}, d.Fields...)
	if d.Webhook {
		fields = append(fields, webhookFields...)
	}
	descriptor := model.EventDescriptor{
		Name:        d.Name,
		Group:       d.Group,
		Label:       d.Label,
		Description: d.Description,
		Version:     1,
		Fields:      fields,
		Visibility:  model.EventVisibilityAny,
	}
	if d.Restricted && privateContent {
		descriptor.Visibility = model.EventVisibilityAllowlist
		descriptor.AllowedSubscribers = trusted
	}
	return descriptor
}

func issueEvent(name, label, description string, extra ...model.EventField) busEventDef {
	return busEventDef{
		Name: name, Group: busGroupIssues, Label: label, Description: description,
		Webhook: true, Restricted: true, Fields: withFields(issueFields, extra),
	}
}

func commentEvent(name, label, description string) busEventDef {
	return busEventDef{
		Name: name, Group: busGroupIssues, Label: label, Description: description,
		Webhook: true, Restricted: true, Fields: withFields(issueFields, commentFields),
	}
}

func subscriptionEvent(name, label, description string) busEventDef {
	return busEventDef{
		Name: name, Group: busGroupSubscriptions, Label: label, Description: description,
		Restricted: true, Fields: subscriptionFields,
	}
}

var busEvents = []busEventDef{
	issueEvent(eventIssueCreated, "Issue created", "A Jira issue was created."),
	issueEvent(eventIssueDeleted, "Issue deleted", "A Jira issue was deleted."),
	issueEvent(eventIssueTransitioned, "Issue transitioned", "A Jira issue moved to another status.",
		textField("from_status", "From status", "Name of the previous status."),
		textField("to_status", "To status", "Name of the new status."),
	),
	issueEvent(eventIssueResolved, "Issue resolved", "A Jira issue got a resolution."),
	issueEvent(eventIssueReopened, "Issue reopened", "A Jira issue's resolution was cleared.",
		textField("previous_resolution", "Previous resolution", "Name of the resolution that was cleared."),
	),
	issueEvent(eventIssueAssigned, "Issue assigned", "A Jira issue was assigned, or created with an assignee. The assignee fields name the new assignee."),
	issueEvent(eventIssueLabeled, "Issue labeled", "A label was added to a Jira issue, or the issue was created with it. Sent once per added label.",
		textField("label", "Label", "The added label."),
	),
	issueEvent(eventIssuePriorityChanged, "Issue priority changed", "A Jira issue's priority changed.",
		textField("from_priority", "From priority", "Name of the previous priority; omitted when there was none."),
		textField("to_priority", "To priority", "Name of the new priority; omitted when it was cleared."),
	),
	commentEvent(eventIssueCommentCreated, "Issue comment created", "A comment was added to a Jira issue."),
	commentEvent(eventIssueCommentUpdated, "Issue comment updated", "A comment on a Jira issue was edited."),
	commentEvent(eventIssueCommentDeleted, "Issue comment deleted", "A comment on a Jira issue was deleted."),
	{
		Name: eventAccountConnected, Group: busGroupAccounts, Label: "Jira account connected",
		Description: "A Mattermost user connected a Jira account.",
		Fields: []model.EventField{
			idField("user_id", "User", "Mattermost user who connected a Jira account."),
			fieldInstanceURL,
			textField("jira_id", "Jira account", "Jira account ID (Cloud) or username (Server and Data Center) of the connected account."),
			textField("jira_name", "Jira name", "Display name of the connected Jira account."),
		},
	},
	{
		Name: eventAccountDisconnected, Group: busGroupAccounts, Label: "Jira account disconnected",
		Description: "A Mattermost user's Jira account was disconnected, by the user or because Jira rejected its credentials.",
		Fields: []model.EventField{
			idField("user_id", "User", "Mattermost user whose Jira account was disconnected."),
			fieldInstanceURL,
			textField("jira_id", "Jira account", "Jira account ID (Cloud) or username (Server and Data Center) of the disconnected account, when known."),
			textField("jira_name", "Jira name", "Display name of the disconnected Jira account, when known."),
		},
	},
	subscriptionEvent(eventSubscriptionCreated, "Subscription created", "A channel was subscribed to Jira events."),
	subscriptionEvent(eventSubscriptionUpdated, "Subscription updated", "A channel subscription to Jira events was edited."),
	subscriptionEvent(eventSubscriptionDeleted, "Subscription deleted", "A channel subscription to Jira events was deleted."),
}

// mappedEvent is a bus event a webhook causes, before the shared fields are added.
type mappedEvent struct {
	name   string
	fields events.Fields
	// originID is set for events an action can cause, see markAutomation.
	originID string
}

// mapJiraWebhook translates a Jira webhook into bus events. Updates are read from the raw
// changelog, so one webhook can cause several events.
func mapJiraWebhook(jwh *JiraWebhook) []mappedEvent {
	issueKey := jwh.Issue.Key
	if name := webhookCommentEvent(jwh); name != "" {
		m := mappedEvent{name: name, fields: events.Fields{}}
		if name == eventIssueCommentCreated && jwh.Comment.ID != "" {
			m.originID = commentOrigin(jwh.Comment.ID)
		}
		return []mappedEvent{m}
	}

	switch jwh.WebhookEvent {
	case issueCreated:
		mapped := []mappedEvent{{name: eventIssueCreated, fields: events.Fields{}, originID: issueOrigin(issueKey)}}
		if jwh.Issue.Fields != nil {
			if assigned, ok := assignedEvent(jwh); ok {
				mapped = append(mapped, assigned)
			}
			mapped = append(mapped, labeledEvents(issueKey, jwh.Issue.Fields.Labels)...)
		}
		return mapped
	case issueDeleted:
		return []mappedEvent{{name: eventIssueDeleted, fields: events.Fields{}}}
	case issueUpdated:
	default:
		return nil
	}

	var mapped []mappedEvent
	for _, item := range jwh.ChangeLog.Items {
		from, to := item.FromString, item.ToString
		switch strings.ToLower(item.Field) {
		case assigneeField:
			if item.To == "" && to == "" {
				continue
			}
			if assigned, ok := assignedEvent(jwh); ok {
				mapped = append(mapped, assigned)
			} else {
				mapped = append(mapped, mappedEvent{name: eventIssueAssigned, fields: events.Fields{}})
			}
		case labelsField:
			mapped = append(mapped, labeledEvents(issueKey, addedLabels(from, to))...)
		case statusField:
			fields := events.Fields{}
			setText(fields, "from_status", from)
			setText(fields, "to_status", to)
			mapped = append(mapped, mappedEvent{name: eventIssueTransitioned, fields: fields, originID: issueOrigin(issueKey)})
		case resolutionField:
			switch {
			case from == "" && to != "":
				mapped = append(mapped, mappedEvent{name: eventIssueResolved, fields: events.Fields{}, originID: issueOrigin(issueKey)})
			case from != "" && to == "":
				mapped = append(mapped, mappedEvent{name: eventIssueReopened, fields: events.Fields{
					"previous_resolution": events.Text(from),
				}, originID: issueOrigin(issueKey)})
			}
		case priorityField:
			fields := events.Fields{}
			setText(fields, "from_priority", from)
			setText(fields, "to_priority", to)
			mapped = append(mapped, mappedEvent{name: eventIssuePriorityChanged, fields: fields})
		}
	}
	return mapped
}

// assignedEvent returns issue_assigned for the issue's current assignee. The origin uses the
// assignee on the issue, not the changelog, because Jira Server's changelog has user keys.
func assignedEvent(jwh *JiraWebhook) (mappedEvent, bool) {
	if jwh.Issue.Fields == nil {
		return mappedEvent{}, false
	}
	assignee := jiraUserID(jwh.Issue.Fields.Assignee)
	if assignee == "" {
		return mappedEvent{}, false
	}
	return mappedEvent{name: eventIssueAssigned, fields: events.Fields{}, originID: assigneeOrigin(jwh.Issue.Key, assignee)}, true
}

// labeledEvents returns one issue_labeled event per label. Labels too long for an event value are
// skipped rather than cut, since a cut label names a different label.
func labeledEvents(issueKey string, labels []string) []mappedEvent {
	var mapped []mappedEvent
	for _, label := range labels {
		if label == "" || utf8.RuneCountInString(label) > model.EventTextMaxRunes {
			continue
		}
		mapped = append(mapped, mappedEvent{
			name:     eventIssueLabeled,
			fields:   events.Fields{"label": events.Text(label)},
			originID: labelOrigin(issueKey, label),
		})
	}
	return mapped
}

// addedLabels compares the space-separated label lists of a labels changelog item.
func addedLabels(from, to string) []string {
	previous := strings.Fields(from)
	var added []string
	for _, label := range strings.Fields(to) {
		if !slices.Contains(previous, label) && !slices.Contains(added, label) {
			added = append(added, label)
		}
	}
	return added
}

// webhookCommentEvent returns the comment event of a webhook, or "" when it isn't about a
// comment. It follows ParseWebhook: Jira Server reports comments as issue updates.
func webhookCommentEvent(jwh *JiraWebhook) string {
	switch jwh.WebhookEvent {
	case commentCreated:
		return eventIssueCommentCreated
	case commentUpdated:
		return eventIssueCommentUpdated
	case commentDeleted:
		return eventIssueCommentDeleted
	case issueUpdated:
	default:
		return ""
	}

	switch jwh.IssueEventTypeName {
	case "issue_commented":
		return eventIssueCommentCreated
	case "issue_comment_edited":
		return eventIssueCommentUpdated
	case "issue_comment_deleted":
		return eventIssueCommentDeleted
	case "issue_assigned", "issue_updated", "issue_generic", "issue_resolved", "issue_closed", "issue_work_started", "issue_reopened":
		return ""
	}
	if len(jwh.ChangeLog.Items) > 0 || jwh.Comment.ID == "" {
		return ""
	}
	if jwh.Comment.Updated == jwh.Comment.Created {
		return eventIssueCommentCreated
	}
	return eventIssueCommentUpdated
}

func isCommentBusEvent(name string) bool {
	return name == eventIssueCommentCreated || name == eventIssueCommentUpdated || name == eventIssueCommentDeleted
}

// emitWebhookEvents emits the bus events for a Jira webhook. It must stay cheap when the bus
// isn't registered: nothing is mapped or looked up then.
func (p *Plugin) emitWebhookEvents(jwh *JiraWebhook, instanceID types.ID, deliveryID string) {
	if !p.eventBusReady() || jwh.Issue.Fields == nil {
		return
	}
	mapped := mapJiraWebhook(jwh)
	if len(mapped) == 0 {
		return
	}

	conf := p.getConfig()
	secured := issueIsSecured(&jwh.Issue)
	if secured && conf.SecurityLevelEmptyForJiraSubscriptions {
		return
	}

	users := jiraUserResolver{p: p, instanceID: instanceID, ids: map[string]string{}}
	base := p.webhookEnvelope(jwh, instanceID, deliveryID, secured, &users)
	maps.Copy(base, issueEventFields(&jwh.Issue, conf.HideDecriptionComment, &users))

	for _, m := range mapped {
		if isCommentBusEvent(m.name) {
			if jwh.Comment.Visibility.Value != "" && conf.SecurityLevelEmptyForJiraSubscriptions {
				continue
			}
			maps.Copy(m.fields, commentEventFields(&jwh.Comment, conf.HideDecriptionComment, &users))
		}
		payload := maps.Clone(base)
		maps.Copy(payload, m.fields)
		payload["from_automation"] = events.Bool(m.originID != "" && p.isAutomationEcho(m.name, instanceID, m.originID))
		p.emitRootEvent(m.name, payload, "")
	}
}

// jiraUserResolver looks up the Mattermost users connected to Jira accounts, once per account.
type jiraUserResolver struct {
	p          *Plugin
	instanceID types.ID
	ids        map[string]string
}

func (r *jiraUserResolver) userID(jiraID string) string {
	if jiraID == "" {
		return ""
	}
	if id, ok := r.ids[jiraID]; ok {
		return id
	}
	id := ""
	if mattermostUserID, err := r.p.userStore.LoadMattermostUserID(r.instanceID, jiraID); err == nil && model.IsValidId(mattermostUserID.String()) {
		id = mattermostUserID.String()
	}
	r.ids[jiraID] = id
	return id
}

// jiraUserID is how the plugin identifies a Jira user: the account ID on Cloud, the username on
// Server and Data Center.
func jiraUserID(user *jira.User) string {
	if user == nil {
		return ""
	}
	if user.AccountID != "" {
		return user.AccountID
	}
	return user.Name
}

// setUserFields sets <prefix>_jira_id, <prefix>_name and <prefix>_user_id for a Jira user.
func setUserFields(fields events.Fields, prefix string, user *jira.User, users *jiraUserResolver) {
	jiraID := jiraUserID(user)
	if jiraID == "" {
		return
	}
	fields[prefix+"_jira_id"] = events.Text(jiraID)
	setText(fields, prefix+"_name", user.DisplayName)
	if users != nil {
		setText(fields, prefix+"_user_id", users.userID(jiraID))
	}
}

func (p *Plugin) webhookEnvelope(jwh *JiraWebhook, instanceID types.ID, deliveryID string, secured bool, users *jiraUserResolver) events.Fields {
	issue := &jwh.Issue
	baseURL := strings.TrimSuffix(jwh.JiraBaseURL, "/")
	if baseURL == "" {
		baseURL = strings.TrimSuffix(instanceID.String(), "/")
	}

	fields := events.Fields{
		"instance_url": events.Text(instanceID.String()),
		"secured":      events.Bool(secured),
	}
	project := issue.Fields.Project
	setText(fields, "project_key", project.Key)
	setInt(fields, "project_id", project.ID)
	setText(fields, "project_name", project.Name)
	if project.Key != "" {
		fields["project_url"] = events.Text(baseURL + "/browse/" + project.Key)
	}
	if issue.Key != "" {
		fields["url"] = events.Text(baseURL + "/browse/" + issue.Key)
	}
	if secured {
		setText(fields, "security_level", issueSecurityLevelName(issue))
	}

	actor := &jwh.User
	if jiraUserID(actor) == "" {
		switch {
		case jwh.Comment.UpdateAuthor.AccountID != "" || jwh.Comment.UpdateAuthor.Name != "":
			actor = &jwh.Comment.UpdateAuthor
		default:
			actor = &jwh.Comment.Author
		}
	}
	setUserFields(fields, "actor", actor, users)
	fields["actor_is_app"] = events.Bool(actor.AccountType == "app")

	if jwh.Timestamp > 0 {
		fields["timestamp"] = events.Text(time.UnixMilli(jwh.Timestamp).UTC().Format(time.RFC3339))
	}
	setText(fields, "delivery_id", deliveryID)
	return fields
}

// issueEventFields builds the issue fields shared by issue and comment events.
func issueEventFields(issue *jira.Issue, hideText bool, users *jiraUserResolver) events.Fields {
	fields := issueValues(issue, model.EventTextMaxRunes, users)
	if !hideText {
		setText(fields, "description", excerpt(issue.Fields.Description, model.EventTextMaxRunes))
	}
	return fields
}

// issueValues builds the issue fields shared by events and action results, other than the
// description, with text and lists cut at limit runes.
func issueValues(issue *jira.Issue, limit int, users *jiraUserResolver) events.Fields {
	f := issue.Fields
	fields := events.Fields{}
	setText(fields, "issue_key", issue.Key)
	setInt(fields, "issue_id", issue.ID)
	setText(fields, "issue_type", f.Type.Name)
	setText(fields, "summary", excerpt(f.Summary, limit))
	if f.Status != nil {
		setText(fields, "status", f.Status.Name)
		setText(fields, "status_category", f.Status.StatusCategory.Key)
	}
	if f.Priority != nil {
		setText(fields, "priority", f.Priority.Name)
	}
	if f.Resolution != nil {
		setText(fields, "resolution", f.Resolution.Name)
	}
	setText(fields, "labels", joinWhole(f.Labels, limit))
	setText(fields, "components", joinWhole(componentNames(f.Components), limit))
	setText(fields, "fix_versions", joinWhole(fixVersionNames(f.FixVersions), limit))
	setUserFields(fields, "assignee", f.Assignee, users)
	setUserFields(fields, "reporter", f.Reporter, users)
	if f.Parent != nil {
		setText(fields, "parent_key", f.Parent.Key)
	}
	if due := time.Time(f.Duedate); !due.IsZero() {
		fields["due_date"] = events.Text(due.Format(time.DateOnly))
	}
	setTime(fields, "created_at", time.Time(f.Created))
	setTime(fields, "updated_at", time.Time(f.Updated))
	return fields
}

func commentEventFields(comment *jira.Comment, hideText bool, users *jiraUserResolver) events.Fields {
	fields := events.Fields{}
	setInt(fields, "comment_id", comment.ID)
	if !hideText {
		setText(fields, "comment", excerpt(comment.Body, model.EventTextMaxRunes))
	}
	setUserFields(fields, "comment_author", &comment.Author, users)
	setText(fields, "comment_visibility", comment.Visibility.Value)
	return fields
}

func issueIsSecured(issue *jira.Issue) bool {
	return getIssueFieldValue(issue, securityLevelField).Len() > 0
}

// issueSecurityLevelName returns the name of the issue's security level, when Jira sent it.
func issueSecurityLevelName(issue *jira.Issue) string {
	level, ok := issue.Fields.Unknowns.Value(securityLevelField)
	if !ok {
		return ""
	}
	if m, ok := level.(map[string]any); ok {
		name, _ := m["name"].(string)
		return name
	}
	return ""
}

func componentNames(components []*jira.Component) []string {
	var names []string
	for _, c := range components {
		if c != nil {
			names = append(names, c.Name)
		}
	}
	return names
}

func fixVersionNames(versions []*jira.FixVersion) []string {
	var names []string
	for _, v := range versions {
		if v != nil {
			names = append(names, v.Name)
		}
	}
	return names
}

// setText sets a text value unless it is empty, since unknown values are omitted.
func setText(fields events.Fields, key, value string) {
	if value != "" {
		fields[key] = events.Text(value)
	}
}

// setInt sets a numeric Jira ID, which Jira sends as a string, unless it is not a number.
func setInt(fields events.Fields, key, value string) {
	if n, err := strconv.ParseInt(value, 10, 64); err == nil {
		fields[key] = events.Int(n)
	}
}

func setTime(fields events.Fields, key string, t time.Time) {
	if !t.IsZero() {
		fields[key] = events.Text(t.UTC().Format(time.RFC3339))
	}
}

// excerpt trims s and shortens it to at most limit runes, ending with … when cut.
func excerpt(s string, limit int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	runes := []rune(s)
	return strings.TrimSpace(string(runes[:limit-1])) + "…"
}

// joinWhole joins items with commas, leaving out the items after the last one that fits in limit
// runes, so no item is ever cut.
func joinWhole(items []string, limit int) string {
	var b strings.Builder
	n := 0
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		size := utf8.RuneCountInString(item)
		if n > 0 {
			size += len(", ")
		}
		if n+size > limit {
			break
		}
		if n > 0 {
			b.WriteString(", ")
		}
		b.WriteString(item)
		n += size
	}
	return b.String()
}

func sortedElems(set StringSet) []string {
	elems := set.Elems()
	slices.Sort(elems)
	return elems
}

// emitAccountEvent emits account_connected or account_disconnected. originUserID is the user who
// made the change, or empty when the plugin did, as when Jira rejected the user's credentials.
func (p *Plugin) emitAccountEvent(name string, userID, instanceID types.ID, connection *Connection, originUserID string) {
	if !model.IsValidId(userID.String()) || !p.eventBusReady() {
		return
	}
	payload := events.Fields{
		"user_id":      events.Text(userID.String()),
		"instance_url": events.Text(instanceID.String()),
	}
	if connection != nil {
		setText(payload, "jira_id", connection.JiraAccountID().String())
		setText(payload, "jira_name", connection.DisplayName)
	}
	p.emitRootEvent(name, payload, originUserID)
}

// emitSubscriptionEvent emits a subscription event for a change userID made.
func (p *Plugin) emitSubscriptionEvent(name string, sub *ChannelSubscription, instanceID types.ID, userID string) {
	if sub == nil || !p.eventBusReady() {
		return
	}
	payload := events.Fields{
		"instance_url": events.Text(instanceID.String()),
	}
	setText(payload, "subscription_id", sub.ID)
	setText(payload, "subscription_name", sub.Name)
	if model.IsValidId(sub.ChannelID) {
		payload["channel_id"] = events.Text(sub.ChannelID)
		if channel, err := p.client.Channel.Get(sub.ChannelID); err == nil && model.IsValidId(channel.TeamId) {
			payload["team_id"] = events.Text(channel.TeamId)
		}
	}
	setText(payload, "projects", joinWhole(sortedElems(sub.Filters.Projects), model.EventTextMaxRunes))
	setText(payload, "issue_types", joinWhole(sortedElems(sub.Filters.IssueTypes), model.EventTextMaxRunes))
	setText(payload, "events", joinWhole(sortedElems(sub.Filters.Events), model.EventTextMaxRunes))
	originUserID := ""
	if model.IsValidId(userID) {
		payload["changed_by_user_id"] = events.Text(userID)
		originUserID = userID
	}
	p.emitRootEvent(name, payload, originUserID)
}
