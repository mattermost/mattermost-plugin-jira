// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	jira "github.com/andygrunwald/go-jira"
	"github.com/gorilla/mux"
	"github.com/pkg/errors"

	"github.com/trivago/tgo/tcontainer"

	"github.com/mattermost/mattermost/server/public/model"

	"github.com/mattermost/mattermost-plugin-jira/server/utils"
	"github.com/mattermost/mattermost-plugin-jira/server/utils/kvstore"
	"github.com/mattermost/mattermost-plugin-jira/server/utils/types"
)

const (
	JiraSubscriptionsKey = "jirasub"
	templateKey          = "templates"

	FilterIncludeAny     = "include_any"
	FilterIncludeAll     = "include_all"
	FilterExcludeAny     = "exclude_any"
	FilterEmpty          = "empty"
	FilterIncludeOrEmpty = "include_or_empty"

	MaxSubscriptionTemplateNameLength = 100

	QueryParamProjectKey        = "project_key"
	QueryParamChannelID         = "channel_id"
	MaxSubscriptionNameLength   = 100
	CommentVisibility           = "commentVisibility"
	TeamFilter                  = "teamField"
	CommentVisibilityGroupType  = "group"
	maxDMGMChannelMembers       = 200
	emptyChannelMemberScanLimit = 20
	emptyChannelScanPageSize    = 100
	emptyChannelMaxScanPages    = 10
	closingPostAttempts         = 3
)

var (
	closingPostRetryDelay = time.Second
	errChannelNotEmpty    = errors.New("channel has an active member")
)

type FieldFilter struct {
	Key       string    `json:"key"`
	Inclusion string    `json:"inclusion"`
	Values    StringSet `json:"values"`
}

type SubscriptionFilters struct {
	Events     StringSet     `json:"events"`
	Projects   StringSet     `json:"projects"`
	IssueTypes StringSet     `json:"issue_types"`
	Fields     []FieldFilter `json:"fields"`
}

type ChannelSubscription struct {
	ID         string              `json:"id"`
	ChannelID  string              `json:"channel_id"`
	Filters    SubscriptionFilters `json:"filters"`
	Name       string              `json:"name"`
	InstanceID types.ID            `json:"instance_id"`
}

type SubscriptionTemplate struct {
	ID         string               `json:"id"`
	ChannelID  string               `json:"channel_id"`
	Filters    *SubscriptionFilters `json:"filters"`
	Name       string               `json:"name"`
	InstanceID types.ID             `json:"instance_id"`
}

type ChannelSubscriptions struct {
	ByID          map[string]ChannelSubscription `json:"by_id"`
	IDByChannelID map[string]StringSet           `json:"id_by_channel_id"`
	IDByEvent     map[string]StringSet           `json:"id_by_event"`
}

func NewChannelSubscriptions() *ChannelSubscriptions {
	return &ChannelSubscriptions{
		ByID:          map[string]ChannelSubscription{},
		IDByChannelID: map[string]StringSet{},
		IDByEvent:     map[string]StringSet{},
	}
}

func (s *ChannelSubscriptions) remove(sub *ChannelSubscription) {
	delete(s.ByID, sub.ID)

	s.IDByChannelID[sub.ChannelID] = s.IDByChannelID[sub.ChannelID].Subtract(sub.ID)

	for _, event := range sub.Filters.Events.Elems() {
		s.IDByEvent[event] = s.IDByEvent[event].Subtract(sub.ID)
	}
}

func (s *ChannelSubscriptions) add(newSubscription *ChannelSubscription) {
	s.ByID[newSubscription.ID] = *newSubscription
	s.IDByChannelID[newSubscription.ChannelID] = s.IDByChannelID[newSubscription.ChannelID].Add(newSubscription.ID)
	for _, event := range newSubscription.Filters.Events.Elems() {
		s.IDByEvent[event] = s.IDByEvent[event].Add(newSubscription.ID)
	}
}

type Subscriptions struct {
	PluginVersion string
	Channel       *ChannelSubscriptions
}

type SubscriptionTemplateCollection map[string]*SubscriptionTemplate

type SubscriptionTemplates struct {
	ByID        map[string]SubscriptionTemplate           `json:"by_id"`
	ByProjectID map[string]SubscriptionTemplateCollection `json:"by_project_id"`
}

type Templates struct {
	PluginVersion string
	Templates     *SubscriptionTemplates
}

func NewSubscriptions() *Subscriptions {
	return &Subscriptions{
		PluginVersion: manifest.Version,
		Channel:       NewChannelSubscriptions(),
	}
}

func NewSubscriptionTemplates() *SubscriptionTemplates {
	return &SubscriptionTemplates{
		ByID:        map[string]SubscriptionTemplate{},
		ByProjectID: map[string]SubscriptionTemplateCollection{},
	}
}

func NewTemplates() *Templates {
	return &Templates{
		PluginVersion: manifest.Version,
		Templates:     NewSubscriptionTemplates(),
	}
}

func SubscriptionsFromJSON(bytes []byte, instanceID types.ID) (*Subscriptions, error) {
	var subs *Subscriptions
	if len(bytes) != 0 {
		unmarshalErr := json.Unmarshal(bytes, &subs)
		if unmarshalErr != nil {
			return nil, unmarshalErr
		}
		subs.PluginVersion = manifest.Version
	} else {
		subs = NewSubscriptions()
	}

	// Backfill instance id's for old subscriptions
	for subID, sub := range subs.Channel.ByID {
		sub.InstanceID = instanceID
		subs.Channel.ByID[subID] = sub
	}

	return subs, nil
}

func SubscriptionTemplatesFromJSON(bytes []byte) (*Templates, error) {
	var subs *Templates
	if len(bytes) != 0 {
		if unmarshalErr := json.Unmarshal(bytes, &subs); unmarshalErr != nil {
			return nil, unmarshalErr
		}
		subs.PluginVersion = manifest.Version
	} else {
		subs = NewTemplates()
	}

	return subs, nil
}

func (p *Plugin) getUserID() string {
	return p.getConfig().botUserID
}

func (p *Plugin) matchesSubscriptionFilters(wh *webhook, instanceID types.ID, filters SubscriptionFilters) bool {
	webhookEvents := wh.Events()
	foundEvent := false
	eventTypes := filters.Events
	if eventTypes.Intersection(webhookEvents).Len() > 0 {
		foundEvent = true
	} else if eventTypes.ContainsAny(eventUpdatedAny) {
		for _, eventType := range webhookEvents.Elems() {
			if strings.HasPrefix(eventType, "event_updated") || strings.HasSuffix(eventType, "comment") {
				foundEvent = true
			}
		}
	}

	if !foundEvent {
		return false
	}

	issue := &wh.JiraWebhook.Issue
	teamFieldKeys := p.getTeamFieldKeys(instanceID)

	if filters.IssueTypes.Len() != 0 && !filters.IssueTypes.ContainsAny(issue.Fields.Type.ID) {
		return false
	}

	if filters.Projects.Len() != 0 && !filters.Projects.ContainsAny(issue.Fields.Project.Key) {
		return false
	}

	containsSecurityLevelFilter := false
	useEmptySecurityLevel := p.getConfig().SecurityLevelEmptyForJiraSubscriptions
	for _, field := range filters.Fields {
		inclusion := field.Inclusion

		// Broken filter, values must be provided
		if inclusion == "" || (field.Values.Len() == 0 && inclusion != FilterEmpty) {
			return false
		}

		if field.Key == securityLevelField {
			containsSecurityLevelFilter = true
			if inclusion == FilterExcludeAny && useEmptySecurityLevel {
				inclusion = FilterEmpty
			}
		}

		value := getIssueFieldValue(issue, field.Key)
		if field.Key == CommentVisibility {
			value = updateCommentVisibilityValue(value, wh)
		}

		if field.Key == TeamFilter {
			if len(teamFieldKeys) == 0 {
				p.client.Log.Warn("Jira team field is unresolved for this instance, skipping team subscription filter",
					"instance_id", string(instanceID))
				return false
			}
			value = updateTeamValue(value, issue, teamFieldKeys)
		}

		if shouldAddVisibleToAllUsersToFieldValues(wh, field) {
			field.Values = field.Values.Add(visibleToAllUsers)
		}

		if !isValidFieldInclusion(field, value, inclusion) {
			return false
		}
	}

	if !containsSecurityLevelFilter && useEmptySecurityLevel {
		securityLevel := getIssueFieldValue(issue, securityLevelField)
		if securityLevel.Len() > 0 {
			return false
		}
	}

	return true
}

func updateCommentVisibilityValue(value StringSet, wh *webhook) StringSet {
	if wh.Comment.Visibility.Value != "" && wh.Comment.Visibility.Type == CommentVisibilityGroupType {
		return value.Add(wh.Comment.Visibility.Value)
	}

	return value.Add(visibleToAllUsers)
}

type JiraTeamData struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func hasTeamFilter(filters SubscriptionFilters) bool {
	for _, field := range filters.Fields {
		if field.Key == TeamFilter {
			return true
		}
	}

	return false
}

func updateTeamValue(value StringSet, issue *jira.Issue, teamFieldKeys map[string]struct{}) StringSet {
	if issue == nil || len(teamFieldKeys) == 0 {
		return value
	}

	for key := range teamFieldKeys {
		fieldValues := getTeamFieldValue(issue, key)
		if fieldValues.Len() == 0 {
			continue
		}
		value = value.Add(fieldValues.Elems()...)
	}

	return value
}

func getTeamFieldValue(issue *jira.Issue, key string) StringSet {
	m, exists := issue.Fields.Unknowns.Value(key)
	if !exists || m == nil {
		return nil
	}

	result := NewStringSet()
	switch v := m.(type) {
	case map[string]interface{}:
		if id, ok := v["id"].(string); ok {
			result = result.Add(id)
		} else if numID, ok := v["id"].(float64); ok {
			result = result.Add(fmt.Sprintf("%.0f", numID))
		}
		if name, ok := v["name"].(string); ok {
			result = result.Add(name)
		}
		if title, ok := v["title"].(string); ok {
			result = result.Add(title)
		}
	case string:
		result = result.Add(v)
	}

	return result
}

func shouldAddVisibleToAllUsersToFieldValues(wh *webhook, field FieldFilter) bool {
	return !(wh.eventTypes[commentCreated] || wh.eventTypes[commentUpdated]) && field.Inclusion != FilterIncludeAll && field.Inclusion != FilterExcludeAny
}

func isValidFieldInclusion(field FieldFilter, value StringSet, inclusion string) bool {
	containsAny := value.ContainsAny(field.Values.Elems()...)
	containsAll := value.ContainsAll(field.Values.Elems()...)

	if (inclusion == FilterIncludeAny && !containsAny) ||
		(inclusion == FilterIncludeAll && !containsAll) ||
		(inclusion == FilterExcludeAny && containsAny) ||
		(inclusion == FilterEmpty && value.Len() > 0) ||
		(inclusion == FilterIncludeOrEmpty && !containsAny && value.Len() > 0) {
		return false
	}

	return true
}

func (p *Plugin) getChannelsSubscribed(wh *webhook, instanceID types.ID) ([]ChannelSubscription, error) {
	subs, err := p.getSubscriptions(instanceID)
	if err != nil {
		return nil, err
	}

	var channelSubscriptions []ChannelSubscription
	subscriptionMap := make(map[string]bool)
	subIds := subs.Channel.ByID
	for _, sub := range subIds {
		if p.matchesSubscriptionFilters(wh, instanceID, sub.Filters) {
			if !subscriptionMap[sub.ChannelID] {
				subscriptionMap[sub.ChannelID] = true
				channelSubscriptions = append(channelSubscriptions, sub)
			}
		}
	}

	return channelSubscriptions, nil
}

func (p *Plugin) getSubscriptions(instanceID types.ID) (*Subscriptions, error) {
	subKey := keyWithInstanceID(instanceID, JiraSubscriptionsKey)
	var data []byte
	err := p.client.KV.Get(subKey, &data)
	if err != nil {
		return nil, err
	}
	return SubscriptionsFromJSON(data, instanceID)
}
func (p *Plugin) getTemplates(instanceID types.ID) (*Templates, error) {
	subKey := keyWithInstanceID(instanceID, templateKey)
	data, appErr := p.API.KVGet(subKey)
	if appErr != nil {
		return nil, appErr
	}

	return SubscriptionTemplatesFromJSON(data)
}

func (p *Plugin) getSubscriptionsForChannel(instanceID types.ID, channelID string) ([]ChannelSubscription, error) {
	subs, err := p.getSubscriptions(instanceID)
	if err != nil {
		return nil, err
	}

	channelSubscriptions := []ChannelSubscription{}
	for _, channelSubscriptionID := range subs.Channel.IDByChannelID[channelID].Elems() {
		channelSubscriptions = append(channelSubscriptions, subs.Channel.ByID[channelSubscriptionID])
	}

	sort.Slice(channelSubscriptions, func(i, j int) bool {
		return channelSubscriptions[i].Name < channelSubscriptions[j].Name
	})

	return channelSubscriptions, nil
}

func (p *Plugin) getSubscriptionTemplatesForInstance(instanceID types.ID) (*Templates, error) {
	subs, err := p.getTemplates(instanceID)
	if err != nil {
		return nil, err
	}

	return subs, nil
}

func (p *Plugin) getSubscriptionTemplatesByID(instanceID, templateID types.ID) (*SubscriptionTemplate, error) {
	subs, err := p.getTemplates(instanceID)
	if err != nil {
		return nil, err
	}

	sub, ok := subs.Templates.ByID[string(templateID)]
	if !ok {
		return nil, errTemplateNotFound
	}
	return &sub, nil
}

var (
	errTemplateNotFound       = errors.New("subscription template not found")
	errTemplateChannelChanged = errors.New("subscription template channel changed, please retry")
)

func (p *Plugin) checkCanManageSubscriptionsInChannel(instanceID types.ID, userID, channelID string, rejectDMGM bool) (int, error) {
	if len(channelID) != 26 {
		return http.StatusBadRequest, errors.New("bad channel id")
	}
	if _, err := p.client.Channel.GetMember(channelID, userID); err != nil {
		return http.StatusForbidden, errors.New("not a member of the channel specified")
	}
	if rejectDMGM {
		channel, err := p.client.Channel.Get(channelID)
		if err != nil {
			return http.StatusInternalServerError, errors.Wrap(err, "failed to get channel")
		}
		if channel.Type == model.ChannelTypeDirect || channel.Type == model.ChannelTypeGroup {
			return http.StatusBadRequest, errors.New("subscriptions are not allowed in direct message or group message channels")
		}
	}
	if err := p.hasPermissionToManageSubscription(instanceID, userID, channelID); err != nil {
		return http.StatusForbidden, errors.Wrap(err, "you don't have permission to manage subscriptions")
	}
	return http.StatusOK, nil
}

func templateErrStatus(err error) int {
	switch {
	case errors.Is(err, errTemplateNotFound):
		return http.StatusNotFound
	case errors.Is(err, errTemplateChannelChanged):
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

func (p *Plugin) getChannelSubscription(instanceID types.ID, subscriptionID string) (*ChannelSubscription, error) {
	subs, err := p.getSubscriptions(instanceID)
	if err != nil {
		return nil, err
	}

	subscription, ok := subs.Channel.ByID[subscriptionID]
	if !ok {
		return nil, errors.New("could not find subscription")
	}

	return &subscription, nil
}

func (p *Plugin) removeChannelSubscription(instanceID types.ID, subscriptionID string) error {
	subKey := keyWithInstanceID(instanceID, JiraSubscriptionsKey)
	return p.client.KV.SetAtomicWithRetries(subKey, func(initialBytes []byte) (interface{}, error) {
		subs, err := SubscriptionsFromJSON(initialBytes, instanceID)
		if err != nil {
			return nil, err
		}

		subscription, ok := subs.Channel.ByID[subscriptionID]
		if !ok {
			return nil, errors.New("could not find subscription")
		}

		subs.Channel.remove(&subscription)

		modifiedBytes, marshalErr := json.Marshal(&subs)
		if marshalErr != nil {
			return nil, marshalErr
		}

		return modifiedBytes, nil
	})
}

func isDirectOrGroupChannel(channel *model.Channel) bool {
	return channel.Type == model.ChannelTypeDirect || channel.Type == model.ChannelTypeGroup
}

// channelHasConnectedMember reports whether any non-bot member of channel is still
// connected to instanceID. Channel types other than DM/GM are always allowed, since
// they are not tied to any single user's connection.
func (p *Plugin) channelHasConnectedMember(instanceID types.ID, channel *model.Channel) (bool, error) {
	if !isDirectOrGroupChannel(channel) {
		return true, nil
	}

	botUserID := p.getConfig().botUserID
	members, err := p.client.Channel.ListMembers(channel.Id, 0, maxDMGMChannelMembers)
	if err != nil {
		return false, err
	}

	for _, member := range members {
		if member.UserId == botUserID {
			continue
		}

		connection, err := p.userStore.LoadConnection(instanceID, types.ID(member.UserId))
		if err != nil {
			if errors.Cause(err) != kvstore.ErrNotFound {
				return false, err
			}
			continue
		}

		// A missing connection can also read back as an empty one rather than an error.
		if connection.JiraAccountID() != "" {
			return true, nil
		}
	}

	return false, nil
}

// subscriptionIDsForChannel returns the IDs of subscriptions targeting channelID.
// ByID is scanned directly because the IDByChannelID index can drift from it, e.g.
// for data written before the index existed.
func subscriptionIDsForChannel(subs *ChannelSubscriptions, channelID string) []string {
	var subIDs []string
	for id, sub := range subs.ByID {
		if sub.ChannelID == channelID {
			subIDs = append(subIDs, id)
		}
	}
	return subIDs
}

// removeSubscriptionsForChannel removes all subscriptions targeting channelID and returns
// the ones it removed. Concurrent callers will not both report the same subscription.
func (p *Plugin) removeSubscriptionsForChannel(instanceID types.ID, channelID string) ([]ChannelSubscription, error) {
	return p.removeSubscriptionsForChannelIf(instanceID, channelID, nil)
}

// removeSubscriptionsForChannelIf is removeSubscriptionsForChannel with a check that can
// abort the removal by returning an error. The check runs inside the compare-and-set, so
// it runs again whenever the stored subscriptions change concurrently.
func (p *Plugin) removeSubscriptionsForChannelIf(instanceID types.ID, channelID string, check func() error) ([]ChannelSubscription, error) {
	subs, err := p.getSubscriptions(instanceID)
	if err != nil {
		return nil, err
	}

	if len(subscriptionIDsForChannel(subs.Channel, channelID)) == 0 {
		return nil, nil
	}

	var removed []ChannelSubscription
	subKey := keyWithInstanceID(instanceID, JiraSubscriptionsKey)
	err = p.client.KV.SetAtomicWithRetries(subKey, func(initialBytes []byte) (interface{}, error) {
		removed = nil
		subs, err := SubscriptionsFromJSON(initialBytes, instanceID)
		if err != nil {
			return nil, err
		}

		subIDs := subscriptionIDsForChannel(subs.Channel, channelID)
		if len(subIDs) > 0 && check != nil {
			if err := check(); err != nil {
				return nil, err
			}
		}

		for _, subID := range subIDs {
			if sub, ok := subs.Channel.ByID[subID]; ok {
				subs.Channel.remove(&sub)
				removed = append(removed, sub)
			}
		}

		modifiedBytes, marshalErr := json.Marshal(&subs)
		if marshalErr != nil {
			return nil, marshalErr
		}

		return modifiedBytes, nil
	})
	if err != nil {
		return nil, err
	}

	return removed, nil
}

// channelHasActiveHumanMember reports whether channelID has at least one active, non-bot
// member. Channels with more than emptyChannelMemberScanLimit active members, or whose scan
// exceeds emptyChannelMaxScanPages, are assumed to have one, keeping the check cheap on the
// webhook delivery path and never removing subscriptions on an incomplete scan.
func (p *Plugin) channelHasActiveHumanMember(channelID string) (bool, error) {
	stats, err := p.client.Channel.GetChannelStats(channelID)
	if err != nil {
		return false, err
	}
	if stats.MemberCount == 0 {
		return false, nil
	}
	if stats.MemberCount > emptyChannelMemberScanLimit {
		return true, nil
	}

	// ListInChannel includes deactivated users and pages with live offsets, so members can
	// shift between pages mid-scan. Only report empty when the distinct active bots seen
	// account for every active member, both before and after the scan.
	activeBotIDs := map[string]bool{}
	for page := 0; page < emptyChannelMaxScanPages; page++ {
		users, err := p.client.User.ListInChannel(channelID, model.ChannelSortByUsername, page, emptyChannelScanPageSize)
		if err != nil {
			return false, err
		}
		for _, user := range users {
			if user.DeleteAt != 0 {
				continue
			}
			if !user.IsBot {
				return true, nil
			}
			activeBotIDs[user.Id] = true
		}
		if len(users) < emptyChannelScanPageSize {
			break
		}
		if page == emptyChannelMaxScanPages-1 {
			return true, nil
		}
	}

	statsAfter, err := p.client.Channel.GetChannelStats(channelID)
	if err != nil {
		return false, err
	}
	activeBots := int64(len(activeBotIDs))
	return activeBots != stats.MemberCount || statsAfter.MemberCount != stats.MemberCount, nil
}

// removeSubscriptionsForEmptyChannel removes all subscriptions targeting channelID and
// posts a closing message explaining why notifications have stopped.
func (p *Plugin) removeSubscriptionsForEmptyChannel(instanceID types.ID, channelID string) {
	// Rechecked inside the compare-and-set: a subscription created after someone joins
	// makes the removal retry, and the retry sees the new member.
	removed, err := p.removeSubscriptionsForChannelIf(instanceID, channelID, func() error {
		hasMember, err := p.channelHasActiveHumanMember(channelID)
		if err != nil {
			return errors.WithMessage(err, "failed to check channel members")
		}
		if hasMember {
			return errChannelNotEmpty
		}
		return nil
	})
	if errors.Is(err, errChannelNotEmpty) {
		return
	}
	if err != nil {
		p.client.Log.Warn("Failed to remove subscriptions from empty channel",
			"channelID", channelID, "instanceID", string(instanceID), "error", err.Error())
		return
	}
	if len(removed) == 0 {
		return
	}

	names := make([]string, 0, len(removed))
	for _, sub := range removed {
		names = append(names, fmt.Sprintf("* \"%s\"", sub.Name))
	}
	sort.Strings(names)

	message := "The following Jira subscriptions were removed from this channel because it no longer has any members:\n" +
		strings.Join(names, "\n")
	for attempt := 1; ; attempt++ {
		err = p.client.Post.CreatePost(&model.Post{
			UserId:    p.getConfig().botUserID,
			ChannelId: channelID,
			Message:   message,
		})
		if err == nil {
			return
		}
		if attempt == closingPostAttempts {
			break
		}
		time.Sleep(time.Duration(attempt) * closingPostRetryDelay)
	}
	p.client.Log.Warn("Removed subscriptions from empty channel but failed to post the closing message",
		"channelID", channelID, "instanceID", string(instanceID), "error", err.Error())
}

// cleanupSubscriptionsInEmptiedChannel removes subscriptions, across all instances, that
// target channelID once it has no active human members left.
func (p *Plugin) cleanupSubscriptionsInEmptiedChannel(channelID string) {
	instances, err := p.instanceStore.LoadInstances()
	if err != nil {
		p.client.Log.Warn("Failed to load instances for empty channel subscription cleanup",
			"channelID", channelID, "error", err.Error())
		return
	}

	var subscribedInstanceIDs []types.ID
	for _, instanceID := range instances.IDs() {
		subs, err := p.getSubscriptions(instanceID)
		if err != nil {
			p.client.Log.Warn("Failed to load subscriptions for empty channel subscription cleanup",
				"channelID", channelID, "instanceID", string(instanceID), "error", err.Error())
			continue
		}
		if len(subscriptionIDsForChannel(subs.Channel, channelID)) > 0 {
			subscribedInstanceIDs = append(subscribedInstanceIDs, instanceID)
		}
	}
	if len(subscribedInstanceIDs) == 0 {
		return
	}

	channel, err := p.client.Channel.Get(channelID)
	if err != nil {
		p.client.Log.Warn("Failed to get channel for empty channel subscription cleanup",
			"channelID", channelID, "error", err.Error())
		return
	}
	if isDirectOrGroupChannel(channel) || channel.DeleteAt > 0 {
		return
	}

	hasMember, err := p.channelHasActiveHumanMember(channelID)
	if err != nil {
		p.client.Log.Warn("Failed to check channel members for empty channel subscription cleanup",
			"channelID", channelID, "error", err.Error())
		return
	}
	if hasMember {
		return
	}

	for _, instanceID := range subscribedInstanceIDs {
		p.removeSubscriptionsForEmptyChannel(instanceID, channelID)
	}
}

// cleanupDMSubscriptionsOnDisconnect removes channel subscriptions targeting any DM or
// GM the disconnecting user belongs to, once no member of that channel remains connected
// to instanceID. Must be called after the user's connection has been deleted.
func (p *Plugin) cleanupDMSubscriptionsOnDisconnect(instanceID types.ID, mattermostUserID string) {
	subs, err := p.getSubscriptions(instanceID)
	if err != nil {
		p.client.Log.Warn("Failed to load subscriptions for DM/GM cleanup on disconnect",
			"mattermostUserID", mattermostUserID,
			"instanceID", string(instanceID),
			"error", err.Error())
		return
	}

	channelIDs := map[string]bool{}
	for _, sub := range subs.Channel.ByID {
		channelIDs[sub.ChannelID] = true
	}

	for channelID := range channelIDs {
		channel, err := p.client.Channel.Get(channelID)
		if err != nil {
			p.client.Log.Warn("Failed to get channel for DM/GM subscription cleanup on disconnect",
				"channelID", channelID,
				"instanceID", string(instanceID),
				"error", err.Error())
			continue
		}

		if !isDirectOrGroupChannel(channel) {
			continue
		}

		if _, err := p.client.Channel.GetMember(channelID, mattermostUserID); err != nil {
			// The disconnecting user isn't a member of this DM/GM.
			continue
		}

		hasConnectedMember, err := p.channelHasConnectedMember(instanceID, channel)
		if err != nil {
			p.client.Log.Warn("Failed to check for connected members during DM/GM subscription cleanup",
				"channelID", channelID,
				"instanceID", string(instanceID),
				"error", err.Error())
			continue
		}
		if hasConnectedMember {
			continue
		}

		if _, err := p.removeSubscriptionsForChannel(instanceID, channelID); err != nil {
			p.client.Log.Warn("Failed to clean up DM/GM subscriptions on disconnect",
				"mattermostUserID", mattermostUserID,
				"channelID", channelID,
				"instanceID", string(instanceID),
				"error", err.Error())
		}
	}
}

func (p *Plugin) addChannelSubscription(instanceID types.ID, newSubscription *ChannelSubscription, client Client) error {
	subKey := keyWithInstanceID(instanceID, JiraSubscriptionsKey)
	return p.client.KV.SetAtomicWithRetries(subKey, func(initialBytes []byte) (interface{}, error) {
		subs, err := SubscriptionsFromJSON(initialBytes, instanceID)
		if err != nil {
			return nil, err
		}

		err = p.validateSubscription(instanceID, newSubscription, client)
		if err != nil {
			return nil, err
		}

		newSubscription.ID = model.NewId()
		subs.Channel.add(newSubscription)

		modifiedBytes, marshalErr := json.Marshal(&subs)
		if marshalErr != nil {
			return nil, marshalErr
		}

		return modifiedBytes, nil
	})
}

func (t *SubscriptionTemplates) add(projectKey string, newSubscriptionTemplate *SubscriptionTemplate) {
	t.ByID[newSubscriptionTemplate.ID] = *newSubscriptionTemplate
	if _, valid := t.ByProjectID[projectKey]; !valid {
		t.ByProjectID[projectKey] = make(SubscriptionTemplateCollection)
	}

	t.ByProjectID[projectKey][newSubscriptionTemplate.ID] = newSubscriptionTemplate
}

func (t *SubscriptionTemplates) delete(projectKey, subscriptionTemplateID string) {
	delete(t.ByID, subscriptionTemplateID)
	delete(t.ByProjectID[projectKey], subscriptionTemplateID)
}

func (p *Plugin) addSubscriptionTemplate(instanceID types.ID, newSubscriptionTemplate *SubscriptionTemplate, client Client) error {
	subKey := keyWithInstanceID(instanceID, templateKey)
	return p.client.KV.SetAtomicWithRetries(subKey, func(initialBytes []byte) (interface{}, error) {
		oldSubscriptionTemplates, err := SubscriptionTemplatesFromJSON(initialBytes)
		if err != nil {
			return nil, err
		}

		projectKey := ""
		if newSubscriptionTemplate.Filters.Projects.Len() == 1 {
			projectKey = newSubscriptionTemplate.Filters.Projects.Elems()[0]
		}

		if err = p.validateSubscriptionTemplate(newSubscriptionTemplate, instanceID, client, projectKey); err != nil {
			return nil, err
		}

		newSubscriptionTemplate.ID = model.NewId()
		oldSubscriptionTemplates.Templates.add(projectKey, newSubscriptionTemplate)

		modifiedBytes, marshalErr := json.Marshal(&oldSubscriptionTemplates)
		if marshalErr != nil {
			return nil, marshalErr
		}

		return modifiedBytes, nil
	})
}

func (p *Plugin) editSubscriptionTemplate(instanceID types.ID, modifiedSubscriptionTemplate *SubscriptionTemplate, client Client, authorizedChannelID string) error {
	subKey := keyWithInstanceID(instanceID, templateKey)
	return p.client.KV.SetAtomicWithRetries(subKey, func(initialBytes []byte) (interface{}, error) {
		subscriptionTemplates, err := SubscriptionTemplatesFromJSON(initialBytes)
		if err != nil {
			return nil, err
		}

		oldSubscriptionTemplate, ok := subscriptionTemplates.Templates.ByID[modifiedSubscriptionTemplate.ID]
		if !ok {
			return nil, errTemplateNotFound
		}
		if oldSubscriptionTemplate.ChannelID != authorizedChannelID {
			return nil, errTemplateChannelChanged
		}

		oldProjectKey := ""
		if oldSubscriptionTemplate.Filters.Projects.Len() == 1 {
			oldProjectKey = oldSubscriptionTemplate.Filters.Projects.Elems()[0]
		}

		newProjectKey := ""
		if modifiedSubscriptionTemplate.Filters.Projects.Len() == 1 {
			newProjectKey = modifiedSubscriptionTemplate.Filters.Projects.Elems()[0]
		}

		if err = p.validateSubscriptionTemplate(modifiedSubscriptionTemplate, instanceID, client, newProjectKey); err != nil {
			return nil, err
		}

		subscriptionTemplates.Templates.delete(oldProjectKey, oldSubscriptionTemplate.ID)
		subscriptionTemplates.Templates.add(newProjectKey, modifiedSubscriptionTemplate)

		modifiedBytes, marshalErr := json.Marshal(&subscriptionTemplates)
		if marshalErr != nil {
			return nil, marshalErr
		}

		return modifiedBytes, nil
	})
}

func (p *Plugin) removeSubscriptionTemplate(instanceID types.ID, subscriptionTemplateID, authorizedChannelID string) error {
	subKey := keyWithInstanceID(instanceID, templateKey)
	return p.client.KV.SetAtomicWithRetries(subKey, func(initialBytes []byte) (interface{}, error) {
		oldSubscriptionTemplates, err := SubscriptionTemplatesFromJSON(initialBytes)
		if err != nil {
			return nil, err
		}

		current, ok := oldSubscriptionTemplates.Templates.ByID[subscriptionTemplateID]
		if !ok {
			return nil, errTemplateNotFound
		}
		if current.ChannelID != authorizedChannelID {
			return nil, errTemplateChannelChanged
		}

		projectKey := ""
		if current.Filters != nil && current.Filters.Projects.Len() == 1 {
			projectKey = current.Filters.Projects.Elems()[0]
		}

		oldSubscriptionTemplates.Templates.delete(projectKey, subscriptionTemplateID)

		modifiedBytes, marshalErr := json.Marshal(&oldSubscriptionTemplates)
		if marshalErr != nil {
			return nil, marshalErr
		}

		return modifiedBytes, nil
	})
}

func (p *Plugin) validateSubscriptionTemplate(subscriptionTemplate *SubscriptionTemplate, instanceID types.ID, client Client, projectKey string) error {
	if len(subscriptionTemplate.Name) == 0 {
		return errors.New("please provide a name for the subscription")
	}

	if len(subscriptionTemplate.Name) >= MaxSubscriptionTemplateNameLength {
		return errors.Errorf("please provide a name less than %d characters", MaxSubscriptionTemplateNameLength)
	}

	if len(subscriptionTemplate.Filters.Events) == 0 {
		return errors.New("please provide at least one event type")
	}

	if len(subscriptionTemplate.Filters.IssueTypes) == 0 {
		return errors.New("please provide at least one issue type")
	}

	if (len(subscriptionTemplate.Filters.Projects)) == 0 {
		return errors.New("please provide a project identifier")
	}

	if _, err := client.GetProject(projectKey); err != nil {
		return errors.WithMessagef(err, "failed to get project %q", projectKey)
	}

	templates, err := p.getSubscriptionTemplatesForInstance(instanceID)
	if err != nil {
		return err
	}

	for _, template := range templates.Templates.ByProjectID[projectKey] {
		if template.Name == subscriptionTemplate.Name && template.ID != subscriptionTemplate.ID {
			return errors.Errorf("Subscription name, '%s', already exists. Please choose another name.", subscriptionTemplate.Name)
		}
	}

	return nil
}

func (p *Plugin) validateSubscription(instanceID types.ID, subscription *ChannelSubscription, client Client) error {
	if len(subscription.Name) == 0 {
		return errors.New("please provide a name for the subscription")
	}

	if len(subscription.Name) > MaxSubscriptionNameLength {
		return errors.Errorf("please provide a name less than %d characters", MaxSubscriptionNameLength)
	}

	if len(subscription.Filters.Events) == 0 {
		return errors.New("please provide at least one event type")
	}

	if len(subscription.Filters.IssueTypes) == 0 {
		return errors.New("please provide at least one issue type")
	}

	if (len(subscription.Filters.Projects)) == 0 {
		return errors.New("please provide a project identifier")
	}

	projectKey := subscription.Filters.Projects.Elems()[0]

	var securityLevels StringSet
	useEmptySecurityLevel := p.getConfig().SecurityLevelEmptyForJiraSubscriptions
	for _, field := range subscription.Filters.Fields {
		if field.Key != securityLevelField {
			continue
		}

		if field.Inclusion == FilterEmpty {
			continue
		}

		if field.Inclusion == FilterExcludeAny && useEmptySecurityLevel {
			return errors.New("security level does not allow for an \"Exclude\" clause")
		}

		if securityLevels == nil {
			securityLevelsArray, err := p.getSecurityLevelsForProject(client, projectKey)
			if err != nil {
				return errors.Wrap(err, "failed to get security levels for project")
			}

			securityLevels = NewStringSet(securityLevelsArray...)
		}

		if !securityLevels.ContainsAll(field.Values.Elems()...) {
			return errors.New("invalid access to security level")
		}
	}

	channelID := subscription.ChannelID
	subs, err := p.getSubscriptionsForChannel(instanceID, channelID)
	if err != nil {
		return err
	}

	for subID := range subs {
		if subs[subID].Name == subscription.Name && subs[subID].ID != subscription.ID {
			return errors.Errorf("Subscription name, '%s', already exists. Please choose another name.", subs[subID].Name)
		}
	}

	_, err = client.GetProject(projectKey)
	if err != nil {
		return errors.WithMessagef(err, "failed to get project %q", projectKey)
	}

	return nil
}

func (p *Plugin) getSecurityLevelsForProject(client Client, projectKey string) ([]string, error) {
	createMeta, err := client.GetCreateMetaInfo(p.API, &jira.GetQueryOptions{
		Expand:      "projects.issuetypes.fields",
		ProjectKeys: projectKey,
	})
	if err != nil {
		return nil, errors.Wrap(err, "error fetching user security levels")
	}

	if len(createMeta.Projects) == 0 || len(createMeta.Projects[0].IssueTypes) == 0 {
		return nil, errors.Wrapf(err, "no project found for project key %s", projectKey)
	}

	securityLevels1, err := createMeta.Projects[0].IssueTypes[0].Fields.MarshalMap(securityLevelField)
	if err != nil {
		return nil, errors.Wrap(err, "error parsing user security levels")
	}

	allowed, ok := securityLevels1["allowedValues"].([]interface{})
	if !ok {
		return nil, errors.New("error parsing user security levels: failed to type assertion on array")
	}

	out := []string{}
	for _, level := range allowed {
		value, ok := level.(tcontainer.MarshalMap)
		if !ok {
			return nil, errors.New("error parsing user security levels: failed to type assertion on map")
		}

		id, ok := value["id"].(string)
		if !ok {
			return nil, errors.New("error parsing user security levels: failed to type assertion on string")
		}

		out = append(out, id)
	}

	return out, nil
}

func (p *Plugin) editChannelSubscription(instanceID types.ID, modifiedSubscription *ChannelSubscription, client Client) error {
	subKey := keyWithInstanceID(instanceID, JiraSubscriptionsKey)
	return p.client.KV.SetAtomicWithRetries(subKey, func(initialBytes []byte) (interface{}, error) {
		subs, err := SubscriptionsFromJSON(initialBytes, instanceID)
		if err != nil {
			return nil, err
		}

		oldSub, ok := subs.Channel.ByID[modifiedSubscription.ID]
		if !ok {
			return nil, errors.New("existing subscription does not exist")
		}

		err = p.validateSubscription(instanceID, modifiedSubscription, client)
		if err != nil {
			return nil, err
		}

		subs.Channel.remove(&oldSub)
		subs.Channel.add(modifiedSubscription)

		modifiedBytes, marshalErr := json.Marshal(&subs)
		if marshalErr != nil {
			return nil, marshalErr
		}

		return modifiedBytes, nil
	})
}

type InstanceSubMap map[types.ID][]string
type ChannelSubMap map[string]InstanceSubMap
type TeamSubsMap map[string]ChannelSubMap

type SubsGroupedByTeam struct {
	TeamID   string
	TeamName string
	Subs     TeamSubsMap
}

type SubsGroupedByChannel struct {
	ChannelID  string
	NumberSubs int
	SubIds     []string
}

func (p *Plugin) listChannelSubscriptions(instanceID types.ID, teamID string) (string, error) {
	sortedSubs, err := p.getSortedSubscriptions(instanceID)
	if err != nil {
		return "", err
	}

	rows := []string{}

	if sortedSubs == nil {
		rows = append(rows, "There are currently no channels subcriptions to Jira notifications. To add a subscription, navigate to a channel and type `/jira subscribe edit`\n")
		return strings.Join(rows, "\n"), nil
	}
	rows = append(rows, "The following channels have subscribed to Jira notifications. To modify a subscription, navigate to the channel and type `/jira subscribe edit`")

	for _, teamSubs := range sortedSubs {
		// create header for each Team, DM and GM channels
		rows = append(rows, fmt.Sprintf("\n#### %s", teamSubs.TeamName))

		for channelID, channelGroup := range teamSubs.Subs[teamSubs.TeamID] {
			channel, err := p.client.Channel.Get(channelID)
			if err != nil {
				return "", errors.New("failed to get channel")
			}

			// only print channel name once for all subscriptions
			channelRow := fmt.Sprintf("* **%s** (%d):", channel.Name, p.getNumSubsForChannel(channelGroup))
			if teamID == teamSubs.TeamID {
				// only link the channels on the current team
				channelRow = fmt.Sprintf("* **~%s** (%d):", channel.Name, p.getNumSubsForChannel(channelGroup))
			}
			rows = append(rows, channelRow)

			for instanceID, subsIDs := range channelGroup {
				subs, err := p.getSubscriptions(instanceID)
				if err != nil {
					return "", errors.New("failed to get subs")
				}
				rows = append(rows, fmt.Sprintf("\t* (%d) %s", len(subsIDs), instanceID))

				channelSubscriptions := []ChannelSubscription{}
				for _, subID := range subsIDs {
					sub := subs.Channel.ByID[subID]
					if sub.Name == "" {
						sub.Name = "(No Name)"
					}

					channelSubscriptions = append(channelSubscriptions, sub)
				}

				sort.Slice(channelSubscriptions, func(i, j int) bool {
					return channelSubscriptions[i].Name < channelSubscriptions[j].Name
				})

				for _, channelSubscription := range channelSubscriptions {
					rows = append(rows, fmt.Sprintf("\t\t* %s - %s", channelSubscription.Filters.Projects.Elems()[0], channelSubscription.Name))
				}
			}
		}
	}

	return strings.Join(rows, "\n"), nil
}

func (p *Plugin) listSubscriptionsForChannel(instanceID types.ID, channelID string) (string, error) {
	channelSubscriptions, err := p.getSubscriptionsForChannel(instanceID, channelID)
	if err != nil {
		return "", err
	}

	if len(channelSubscriptions) == 0 {
		return "There are currently no subscriptions to Jira notifications in this channel. To add a subscription, type `/jira subscribe edit`\n", nil
	}

	rows := []string{
		"This channel has subscribed to the following Jira notifications. To modify a subscription, type `/jira subscribe edit`",
		fmt.Sprintf("* (%d) %s", len(channelSubscriptions), instanceID),
	}
	for _, channelSubscription := range channelSubscriptions {
		name := channelSubscription.Name
		if name == "" {
			name = "(No Name)"
		}
		rows = append(rows, fmt.Sprintf("\t* %s - %s", channelSubscription.Filters.Projects.Elems()[0], name))
	}

	return strings.Join(rows, "\n"), nil
}

func (p *Plugin) getNumSubsForChannel(channelGroup InstanceSubMap) int {
	totalSubs := 0
	for _, subsIDs := range channelGroup {
		totalSubs += len(subsIDs)
	}
	return totalSubs
}

func (p *Plugin) getSortedSubscriptions(instanceID types.ID) ([]SubsGroupedByTeam, error) {
	var instanceSubs []*Subscriptions
	if instanceID != "" {
		subs, err := p.getSubscriptions(instanceID)
		if err != nil {
			return nil, err
		}
		instanceSubs = append(instanceSubs, subs)
	} else {
		instances, err := p.instanceStore.LoadInstances()
		if err != nil {
			return nil, err
		}

		for _, instanceID := range instances.IDs() {
			subs, err := p.getSubscriptions(instanceID)
			if err != nil {
				return nil, err
			}
			instanceSubs = append(instanceSubs, subs)
		}
	}

	subsMap := make(TeamSubsMap)
	teamDisplayNameMap := make(map[string]string)

	var teams []model.Team
	var dmSubsIds []SubsGroupedByChannel

	for _, subs := range instanceSubs {
		// get teams from subscriptions
		for channelID, subIDs := range subs.Channel.IDByChannelID {
			// channel does not have any subIDs.
			if len(subIDs) == 0 {
				continue
			}

			channel, err := p.client.Channel.Get(channelID)
			if err != nil {
				p.client.Log.Debug("getSortedSubscriptions: failed to get channel.", "channelID", channelID, "error", err)
				continue
			}

			if subsMap[channel.TeamId] == nil {
				subsMap[channel.TeamId] = make(ChannelSubMap)
			}

			if subsMap[channel.TeamId][channelID] == nil {
				subsMap[channel.TeamId][channelID] = make(InstanceSubMap)
			}

			var channelSubIds []string
			for subID := range subIDs {
				channelSubIds = append(channelSubIds, subID)
				instanceID := subs.Channel.ByID[subID].InstanceID
				subsMap[channel.TeamId][channelID][instanceID] = append(subsMap[channel.TeamId][channelID][instanceID], subID)
			}

			grouped := SubsGroupedByChannel{
				ChannelID:  channelID,
				SubIds:     channelSubIds,
				NumberSubs: len(channelSubIds),
			}
			// for DMs and GMs, save to array and go to next team
			if channel.TeamId == "" {
				dmSubsIds = append(dmSubsIds, grouped)
				continue
			}

			// teamMap used to determine if already have the team saved
			_, ok := teamDisplayNameMap[channel.TeamId]
			if !ok {
				team, _ := p.client.Team.Get(channel.TeamId)
				teams = append(teams, *team)
				teamDisplayNameMap[channel.TeamId] = team.DisplayName
			}
		}
	}

	var teamSubs []SubsGroupedByTeam

	// Closures that order the Teams structure.
	displayName := func(p1, p2 *model.Team) bool {
		return p1.DisplayName < p2.DisplayName
	}

	// Sort the teams by the various criteria.
	By(displayName).Sort(teams)

	for _, teamID := range teams {
		teamData := SubsGroupedByTeam{
			TeamID:   teamID.Id,
			TeamName: teamID.DisplayName,
			Subs:     subsMap,
		}
		teamSubs = append(teamSubs, teamData)
	}

	// save all DM and GM channels under a generic teamName
	if len(dmSubsIds) != 0 {
		teamData := SubsGroupedByTeam{
			TeamID:   "",
			TeamName: "Group and Direct Messages",
			Subs:     subsMap,
		}
		teamSubs = append(teamSubs, teamData)
	}

	return teamSubs, nil
}

type By func(p1, p2 *model.Team) bool

// Sort is a method on the function type, By, that sorts the argument slice according to the function.
func (by By) Sort(teams []model.Team) {
	ps := &teamSorter{
		teams: teams,
		by:    by,
	}
	sort.Sort(ps)
}

type teamSorter struct {
	teams []model.Team
	by    func(p1, p2 *model.Team) bool // Closure used in the Less method.
}

// Len is part of sort.Interface.
func (s *teamSorter) Len() int {
	return len(s.teams)
}

// Swap is part of sort.Interface.
func (s *teamSorter) Swap(i, j int) {
	s.teams[i], s.teams[j] = s.teams[j], s.teams[i]
}

// Less is part of sort.Interface. It is implemented by calling the "by" closure in the sorter.
func (s *teamSorter) Less(i, j int) bool {
	return s.by(&s.teams[i], &s.teams[j])
}

func inAllowedGroup(inGroups []*jira.UserGroup, allowedGroups []string) bool {
	for _, inGroup := range inGroups {
		for _, allowedGroup := range allowedGroups {
			if strings.TrimSpace(inGroup.Name) == strings.TrimSpace(allowedGroup) {
				return true
			}
		}
	}
	return false
}

// hasPermissionToManageSubscription checks if MM user has permission to manage subscriptions in given channel.
// returns nil if the user has permission and a descriptive error otherwise.
func (p *Plugin) hasPermissionToManageSubscription(instanceID types.ID, userID, channelID string) error {
	cfg := p.getConfig()

	switch cfg.RolesAllowedToEditJiraSubscriptions {
	case "team_admin":
		if !p.client.User.HasPermissionToChannel(userID, channelID, model.PermissionManageTeam) {
			return errors.New("is not team admin")
		}
	case "channel_admin":
		channel, err := p.client.Channel.Get(channelID)
		if err != nil {
			return errors.Wrap(err, "unable to get channel to check permission")
		}
		switch channel.Type {
		case model.ChannelTypeOpen:
			if !p.client.User.HasPermissionToChannel(userID, channelID, model.PermissionManagePublicChannelProperties) {
				return errors.New("is not channel admin")
			}
		case model.ChannelTypePrivate:
			if !p.client.User.HasPermissionToChannel(userID, channelID, model.PermissionManagePrivateChannelProperties) {
				return errors.New("is not channel admin")
			}
		default:
			return errors.New("can only subscribe in public and private channels")
		}
	case "users":
	default:
		if !p.client.User.HasPermissionTo(userID, model.PermissionManageSystem) {
			return errors.New("is not system admin")
		}
	}

	instance, err := p.instanceStore.LoadInstance(instanceID)
	if err != nil {
		return errors.Wrap(err, "could not load jira instance")
	}

	c, err := p.userStore.LoadConnection(instance.GetID(), types.ID(userID))
	if err != nil {
		return errors.Wrap(err, "could not load jira user")
	}

	if !instance.Common().IsV2Legacy || cfg.GroupsAllowedToEditJiraSubscriptions == "" {
		return nil
	}

	client, err := instance.GetClient(c)
	if err != nil {
		return errors.Wrap(err, "could not get an authenticated Jira client")
	}

	groups, err := client.GetUserGroups(c)
	if err != nil {
		return errors.Wrap(err, "could not get jira user groups")
	}

	allowedGroups := strings.Split(cfg.GroupsAllowedToEditJiraSubscriptions, ",")
	allowedGroups = utils.Map(allowedGroups, strings.TrimSpace)
	if !inAllowedGroup(groups, allowedGroups) {
		return errors.New("not in allowed jira user groups")
	}

	return nil
}

func (p *Plugin) httpSubscribeWebhook(w http.ResponseWriter, r *http.Request, instanceID types.ID) (status int, err error) {
	conf := p.getConfig()

	if conf.Secret == "" {
		return respondErr(w, http.StatusForbidden,
			fmt.Errorf("JIRA plugin not configured correctly; must provide Secret"))
	}

	status, err = verifyHTTPSecret(conf.Secret, r.FormValue("secret"))
	if err != nil {
		return respondErr(w, status, err)
	}

	bb, err := io.ReadAll(r.Body)
	if err != nil {
		return respondErr(w, http.StatusInternalServerError, err)
	}
	if conf.EnableWebhookEventLogging {
		p.client.Log.Debug("Webhook Event Log", "event", string(bb))
	}

	// If there is space in the queue, immediately return a 200; we will process the webhook event async.
	// If the queue is full, return a 503; we will not process that webhook event.
	select {
	case p.webhookQueue <- &webhookMessage{
		InstanceID: instanceID,
		Data:       bb,
		DeliveryID: r.Header.Get("X-Atlassian-Webhook-Identifier"),
	}:
		return http.StatusOK, nil
	default:
		return respondErr(w, http.StatusServiceUnavailable, nil)
	}
}

func (p *Plugin) httpChannelCreateSubscription(w http.ResponseWriter, r *http.Request) (int, error) {
	mattermostUserID := r.Header.Get("Mattermost-User-Id")
	subscription := ChannelSubscription{}
	err := json.NewDecoder(r.Body).Decode(&subscription)
	if err != nil {
		return respondErr(w, http.StatusBadRequest,
			errors.WithMessage(err, "failed to decode incoming request"))
	}

	if len(subscription.ChannelID) != 26 ||
		len(subscription.ID) != 0 {
		return respondErr(w, http.StatusBadRequest,
			fmt.Errorf("channel subscription invalid"))
	}

	if status, permErr := p.checkCanManageSubscriptionsInChannel(subscription.InstanceID, mattermostUserID, subscription.ChannelID, true); permErr != nil {
		return respondErr(w, status, permErr)
	}

	client, _, connection, err := p.getClient(subscription.InstanceID, types.ID(mattermostUserID))
	if err != nil {
		return respondErr(w, http.StatusInternalServerError, err)
	}

	if hasTeamFilter(subscription.Filters) {
		p.discoverTeamFieldKeys(subscription.InstanceID, client)
	}

	err = p.addChannelSubscription(subscription.InstanceID, &subscription, client)
	if err != nil {
		return respondErr(w, http.StatusInternalServerError, err)
	}
	p.emitSubscriptionEvent(eventSubscriptionCreated, &subscription, subscription.InstanceID, mattermostUserID)

	projectKey := ""
	if subscription.Filters.Projects.Len() == 1 {
		projectKey = subscription.Filters.Projects.Elems()[0]
	}
	p.UpdateUserDefaults(types.ID(mattermostUserID), subscription.InstanceID, &SavedFieldValues{
		ProjectKey: projectKey,
	})

	code, err := respondJSON(w, &subscription)
	if err != nil {
		return code, err
	}

	err = p.client.Post.CreatePost(&model.Post{
		UserId:    p.getConfig().botUserID,
		ChannelId: subscription.ChannelID,
		Message:   fmt.Sprintf("Jira subscription, \"%v\", was added to this channel by %v", subscription.Name, connection.DisplayName),
	})
	if err != nil {
		return respondErr(w, http.StatusInternalServerError,
			errors.WithMessage(err, "failed to create notification post"))
	}

	return http.StatusOK, nil
}

func (p *Plugin) httpChannelEditSubscription(w http.ResponseWriter, r *http.Request) (int, error) {
	mattermostUserID := r.Header.Get("Mattermost-User-Id")
	subscription := ChannelSubscription{}
	err := json.NewDecoder(r.Body).Decode(&subscription)
	if err != nil {
		return respondErr(w, http.StatusBadRequest,
			errors.WithMessage(err, "failed to decode incoming request"))
	}

	if len(subscription.ChannelID) != 26 ||
		len(subscription.ID) != 26 {
		return respondErr(w, http.StatusBadRequest,
			fmt.Errorf("channel subscription invalid"))
	}

	existingSub, err := p.getChannelSubscription(subscription.InstanceID, subscription.ID)
	if err != nil {
		return respondErr(w, http.StatusBadRequest,
			errors.Wrap(err, "failed to find existing subscription"))
	}

	if status, permErr := p.checkCanManageSubscriptionsInChannel(subscription.InstanceID, mattermostUserID, existingSub.ChannelID, false); permErr != nil {
		return respondErr(w, status, errors.WithMessage(permErr, "original channel"))
	}

	if status, permErr := p.checkCanManageSubscriptionsInChannel(subscription.InstanceID, mattermostUserID, subscription.ChannelID, true); permErr != nil {
		return respondErr(w, status, errors.WithMessage(permErr, "target channel"))
	}

	client, _, connection, err := p.getClient(subscription.InstanceID, types.ID(mattermostUserID))
	if err != nil {
		return respondErr(w, http.StatusInternalServerError, err)
	}

	if hasTeamFilter(subscription.Filters) {
		p.discoverTeamFieldKeys(subscription.InstanceID, client)
	}

	err = p.editChannelSubscription(subscription.InstanceID, &subscription, client)
	if err != nil {
		return respondErr(w, http.StatusInternalServerError, err)
	}
	p.emitSubscriptionEvent(eventSubscriptionUpdated, &subscription, subscription.InstanceID, mattermostUserID)

	projectKey := ""
	if subscription.Filters.Projects.Len() == 1 {
		projectKey = subscription.Filters.Projects.Elems()[0]
	}
	p.UpdateUserDefaults(types.ID(mattermostUserID), subscription.InstanceID, &SavedFieldValues{
		ProjectKey: projectKey,
	})

	code, err := respondJSON(w, &subscription)
	if err != nil {
		return code, err
	}

	err = p.client.Post.CreatePost(&model.Post{
		UserId:    p.getConfig().botUserID,
		ChannelId: subscription.ChannelID,
		Message:   fmt.Sprintf("Jira subscription, \"%v\", was updated by %v", subscription.Name, connection.DisplayName),
	})
	if err != nil {
		return respondErr(w, http.StatusInternalServerError,
			errors.WithMessage(err, "failed to create notification post"))
	}

	return http.StatusOK, nil
}

func (p *Plugin) httpChannelDeleteSubscription(w http.ResponseWriter, r *http.Request) (int, error) {
	mattermostUserID := r.Header.Get("Mattermost-User-Id")
	params := mux.Vars(r)
	subscriptionID := params["id"]
	if len(subscriptionID) != 26 {
		return respondErr(w, http.StatusBadRequest,
			errors.New("bad subscription id"))
	}

	instanceID := types.ID(r.FormValue("instance_id"))
	subscription, err := p.getChannelSubscription(instanceID, subscriptionID)
	if err != nil {
		return respondErr(w, http.StatusBadRequest,
			errors.Wrap(err, "bad subscription id"))
	}

	if status, permErr := p.checkCanManageSubscriptionsInChannel(instanceID, mattermostUserID, subscription.ChannelID, false); permErr != nil {
		return respondErr(w, status, permErr)
	}

	err = p.removeChannelSubscription(instanceID, subscriptionID)
	if err != nil {
		return respondErr(w, http.StatusInternalServerError,
			errors.Wrap(err, "unable to remove channel subscription"))
	}
	p.emitSubscriptionEvent(eventSubscriptionDeleted, subscription, instanceID, mattermostUserID)

	code, err := respondJSON(w, map[string]interface{}{"status": "OK"})
	if err != nil {
		return code, err
	}

	connection, err := p.userStore.LoadConnection(instanceID, types.ID(mattermostUserID))
	if err != nil {
		return http.StatusInternalServerError, err
	}
	err = p.client.Post.CreatePost(&model.Post{
		UserId:    p.getConfig().botUserID,
		ChannelId: subscription.ChannelID,
		Message:   fmt.Sprintf("Jira subscription, \"%v\", was removed from this channel by %v", subscription.Name, connection.DisplayName),
	})
	if err != nil {
		return respondErr(w, http.StatusInternalServerError,
			errors.WithMessage(err, "failed to create notification post"))
	}
	return http.StatusOK, nil
}

func (p *Plugin) httpChannelGetSubscriptions(w http.ResponseWriter, r *http.Request) (int, error) {
	mattermostUserID := r.Header.Get("Mattermost-User-Id")
	params := mux.Vars(r)
	channelID := params["id"]
	if len(channelID) != 26 {
		return respondErr(w, http.StatusBadRequest,
			errors.New("bad channel id"))
	}
	instanceID := types.ID(r.FormValue("instance_id"))

	if status, permErr := p.checkCanManageSubscriptionsInChannel(instanceID, mattermostUserID, channelID, false); permErr != nil {
		return respondErr(w, status, permErr)
	}

	subscriptions, err := p.getSubscriptionsForChannel(instanceID, channelID)
	if err != nil {
		return respondErr(w, http.StatusInternalServerError,
			errors.Wrap(err, "unable to get channel subscriptions"))
	}

	return respondJSON(w, subscriptions)
}

func (p *Plugin) httpGetSubscriptionTemplates(w http.ResponseWriter, r *http.Request) (int, error) {
	mattermostUserID := r.Header.Get("Mattermost-User-Id")
	instanceID := types.ID(r.FormValue(QueryParamInstanceID))
	if len(instanceID) < 2 {
		return respondErr(w, http.StatusBadRequest, errors.New("bad or missing instance id"))
	}

	if status, permErr := p.checkCanManageSubscriptionsInChannel(instanceID, mattermostUserID, r.FormValue(QueryParamChannelID), false); permErr != nil {
		return respondErr(w, status, permErr)
	}

	subscriptionTemplates, err := p.getSubscriptionTemplatesForInstance(instanceID)
	if err != nil {
		return respondErr(w, http.StatusInternalServerError, errors.Wrap(err, "unable to get subscription templates"))
	}

	client, _, _, err := p.getClient(instanceID, types.ID(mattermostUserID))
	if err != nil {
		return respondErr(w, http.StatusInternalServerError, err)
	}

	var projectKeys []string
	projectKey := r.FormValue(QueryParamProjectKey)
	if len(projectKey) < 1 {
		pList, listErr := client.ListProjects("", -1, false)
		if listErr != nil {
			return respondErr(w, http.StatusInternalServerError, listErr)
		}
		for _, project := range pList {
			projectKeys = append(projectKeys, project.Key)
		}
	} else {
		if _, projErr := client.GetProject(projectKey); projErr != nil {
			return respondErr(w, http.StatusInternalServerError, errors.WithMessagef(projErr, "failed to get project %q", projectKey))
		}
		projectKeys = []string{projectKey}
	}

	canView := p.channelViewChecker(mattermostUserID)
	subTemplates := make([]*SubscriptionTemplate, 0)
	for _, key := range projectKeys {
		for _, subTemplate := range subscriptionTemplates.Templates.ByProjectID[key] {
			if canView(subTemplate.ChannelID) {
				subTemplates = append(subTemplates, subTemplate)
			}
		}
	}

	return respondJSON(w, subTemplates)
}

// channelViewChecker returns a function reporting whether the user can view a channel, caching results per channel.
func (p *Plugin) channelViewChecker(userID string) func(channelID string) bool {
	cache := map[string]bool{}
	return func(channelID string) bool {
		if allowed, ok := cache[channelID]; ok {
			return allowed
		}
		allowed := false
		if len(channelID) == 26 {
			if channel, err := p.client.Channel.Get(channelID); err == nil {
				permission := model.PermissionReadChannel
				if channel.Type == model.ChannelTypeOpen {
					permission = model.PermissionReadPublicChannel
				}
				allowed = p.client.User.HasPermissionToChannel(userID, channelID, permission)
			}
		}
		cache[channelID] = allowed
		return allowed
	}
}

func (p *Plugin) httpEditSubscriptionTemplates(w http.ResponseWriter, r *http.Request) (int, error) {
	mattermostUserID := r.Header.Get("Mattermost-User-Id")
	subscriptionTemplate := SubscriptionTemplate{}
	if err := json.NewDecoder(r.Body).Decode(&subscriptionTemplate); err != nil {
		return respondErr(w, http.StatusBadRequest, errors.WithMessage(err, "failed to decode the incoming request"))
	}

	existing, err := p.getSubscriptionTemplatesByID(subscriptionTemplate.InstanceID, types.ID(subscriptionTemplate.ID))
	if err != nil {
		return respondErr(w, templateErrStatus(err), errors.Wrap(err, "unable to find the subscription template"))
	}

	if status, permErr := p.checkCanManageSubscriptionsInChannel(subscriptionTemplate.InstanceID, mattermostUserID, existing.ChannelID, false); permErr != nil {
		return respondErr(w, status, permErr)
	}
	if status, permErr := p.checkCanManageSubscriptionsInChannel(subscriptionTemplate.InstanceID, mattermostUserID, subscriptionTemplate.ChannelID, true); permErr != nil {
		return respondErr(w, status, permErr)
	}

	client, _, connection, err := p.getClient(subscriptionTemplate.InstanceID, types.ID(mattermostUserID))
	if err != nil {
		return respondErr(w, http.StatusInternalServerError, err)
	}

	if err = p.editSubscriptionTemplate(subscriptionTemplate.InstanceID, &subscriptionTemplate, client, existing.ChannelID); err != nil {
		return respondErr(w, templateErrStatus(err), err)
	}

	_ = p.API.SendEphemeralPost(mattermostUserID, &model.Post{
		UserId:    p.getConfig().botUserID,
		ChannelId: subscriptionTemplate.ChannelID,
		Message:   fmt.Sprintf("Jira subscription template, %q, was updated by %s", subscriptionTemplate.Name, connection.DisplayName),
	})

	code, err := respondJSON(w, &subscriptionTemplate)
	if err != nil {
		return code, err
	}

	return http.StatusOK, nil
}

func (p *Plugin) httpCreateSubscriptionTemplate(w http.ResponseWriter, r *http.Request) (int, error) {
	mattermostUserID := r.Header.Get("Mattermost-User-Id")
	subscriptionTemplate := SubscriptionTemplate{}
	if err := json.NewDecoder(r.Body).Decode(&subscriptionTemplate); err != nil {
		return respondErr(w, http.StatusBadRequest, errors.WithMessage(err, "failed to decode incoming request"))
	}

	if status, permErr := p.checkCanManageSubscriptionsInChannel(subscriptionTemplate.InstanceID, mattermostUserID, subscriptionTemplate.ChannelID, true); permErr != nil {
		return respondErr(w, status, permErr)
	}

	client, _, connection, err := p.getClient(subscriptionTemplate.InstanceID, types.ID(mattermostUserID))
	if err != nil {
		return respondErr(w, http.StatusInternalServerError, err)
	}

	if err = p.addSubscriptionTemplate(subscriptionTemplate.InstanceID, &subscriptionTemplate, client); err != nil {
		return respondErr(w, http.StatusInternalServerError, err)
	}

	_ = p.API.SendEphemeralPost(mattermostUserID, &model.Post{
		UserId:    p.getConfig().botUserID,
		ChannelId: subscriptionTemplate.ChannelID,
		Message:   fmt.Sprintf("Jira subscription template, %q, was added by %s", subscriptionTemplate.Name, connection.DisplayName),
	})

	code, err := respondJSON(w, &subscriptionTemplate)
	if err != nil {
		return code, err
	}

	return http.StatusCreated, nil
}

func (p *Plugin) httpDeleteSubscriptionTemplate(w http.ResponseWriter, r *http.Request) (int, error) {
	mattermostUserID := r.Header.Get("Mattermost-User-Id")

	params := mux.Vars(r)
	subscriptionTemplateID := params["id"]
	if len(subscriptionTemplateID) != 26 {
		return respondErr(w, http.StatusBadRequest, errors.New("bad subscription id"))
	}

	instanceID := types.ID(r.FormValue(QueryParamInstanceID))
	if len(instanceID) < 2 {
		return respondErr(w, http.StatusBadRequest, errors.New("bad or missing instance id"))
	}

	subscriptionTemplate, err := p.getSubscriptionTemplatesByID(instanceID, types.ID(subscriptionTemplateID))
	if err != nil {
		return respondErr(w, templateErrStatus(err), errors.Wrap(err, "unable to find the subscription template"))
	}

	if status, permErr := p.checkCanManageSubscriptionsInChannel(instanceID, mattermostUserID, subscriptionTemplate.ChannelID, false); permErr != nil {
		return respondErr(w, status, permErr)
	}

	_, _, connection, err := p.getClient(instanceID, types.ID(mattermostUserID))
	if err != nil {
		return respondErr(w, http.StatusInternalServerError, err)
	}

	if rErr := p.removeSubscriptionTemplate(instanceID, subscriptionTemplateID, subscriptionTemplate.ChannelID); rErr != nil {
		return respondErr(w, templateErrStatus(rErr), errors.Wrap(rErr, "unable to remove channel subscription template"))
	}

	_ = p.API.SendEphemeralPost(mattermostUserID, &model.Post{
		UserId:    p.getConfig().botUserID,
		ChannelId: subscriptionTemplate.ChannelID,
		Message:   fmt.Sprintf("Jira subscription template, %q, was removed by %s", subscriptionTemplate.Name, connection.DisplayName),
	})

	code, err := respondJSON(w, map[string]interface{}{model.STATUS: model.StatusOk})
	if err != nil {
		return code, err
	}

	return http.StatusOK, nil
}
