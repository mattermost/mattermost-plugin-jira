// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	jira "github.com/andygrunwald/go-jira"

	"github.com/mattermost/mattermost/server/public/pluginapi"

	"github.com/mattermost/mattermost-plugin-jira/server/utils/types"
)

// An action's effect comes back as a Jira webhook that starts a new chain, out of reach of the
// server's loop protection. A short-lived marker lets the webhook side flag it as from_automation.
const (
	automationMarkerPrefix = "evbus_auto_"
	automationMarkerTTL    = 10 * time.Minute
)

// Origin IDs identify the object a change applies to. Issue keys, Jira user IDs and labels are
// compared case-insensitively; issue keys are case-insensitive in Jira.
func issueOrigin(issueKey string) string {
	return "issue:" + strings.ToLower(issueKey)
}

func commentOrigin(commentID string) string {
	return "comment:" + commentID
}

func assigneeOrigin(issueKey, jiraUserID string) string {
	return issueOrigin(issueKey) + ":assignee:" + strings.ToLower(jiraUserID)
}

func labelOrigin(issueKey, label string) string {
	return issueOrigin(issueKey) + ":label:" + strings.ToLower(label)
}

func automationMarkerKey(event string, instanceID types.ID, originID string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{event, strings.ToLower(instanceID.String()), originID}, "\x00")))
	return automationMarkerPrefix + hex.EncodeToString(sum[:16])
}

// markAutomation records that an action just caused the events on the object.
func (p *Plugin) markAutomation(instanceID types.ID, originID string, eventNames ...string) {
	for _, event := range eventNames {
		key := automationMarkerKey(event, instanceID, originID)
		if _, err := p.client.KV.Set(key, []byte{1}, pluginapi.SetExpiry(automationMarkerTTL)); err != nil {
			p.client.Log.Warn("Failed to store event bus automation marker", "event", event, "error", err.Error())
		}
	}
}

func (p *Plugin) isAutomationEcho(event string, instanceID types.ID, originID string) bool {
	var marker []byte
	if err := p.client.KV.Get(automationMarkerKey(event, instanceID, originID), &marker); err != nil {
		p.client.Log.Debug("Failed to read event bus automation marker", "event", event, "error", err.Error())
		return false
	}
	return len(marker) > 0
}

// markCreatedIssue marks the events Jira sends for a new issue: issue_created, issue_assigned
// when Jira assigned it, and one issue_labeled per label.
func (p *Plugin) markCreatedIssue(instanceID types.ID, issueKey string, fields *jira.IssueFields) {
	p.markAutomation(instanceID, issueOrigin(issueKey), eventIssueCreated)
	if fields == nil {
		return
	}
	if assignee := jiraUserID(fields.Assignee); assignee != "" {
		p.markAutomation(instanceID, assigneeOrigin(issueKey, assignee), eventIssueAssigned)
	}
	for _, label := range fields.Labels {
		p.markAutomation(instanceID, labelOrigin(issueKey, label), eventIssueLabeled)
	}
}
