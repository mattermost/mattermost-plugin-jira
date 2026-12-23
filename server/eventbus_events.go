// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"github.com/mattermost/mattermost/server/public/model"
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

// usedEventBusGroups returns the groups that hold at least one registered event.
func usedEventBusGroups() []model.EventGroup {
	used := map[string]bool{}
	for _, def := range busEvents {
		used[def.Group] = true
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
