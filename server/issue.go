// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	jira "github.com/andygrunwald/go-jira"
	"github.com/pkg/errors"

	"github.com/mattermost/mattermost/server/public/model"

	"github.com/mattermost/mattermost-plugin-jira/server/utils"
	"github.com/mattermost/mattermost-plugin-jira/server/utils/types"
)

var (
	issueKeyRegexp = regexp.MustCompile(`^[A-Z][A-Z0-9_]+-\d+$`)
	issueIDRegexp  = regexp.MustCompile(`^\d+$`)
)

func (p *Plugin) computePostActionSignature(issueKey, instanceID string) ([]byte, bool) {
	secret := p.getConfig().Secret
	if secret == "" || issueKey == "" || instanceID == "" {
		return nil, false
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(issueKey))
	mac.Write([]byte("|"))
	mac.Write([]byte(instanceID))
	return mac.Sum(nil), true
}

func (p *Plugin) generatePostActionSignature(issueKey, instanceID string) string {
	sig, ok := p.computePostActionSignature(issueKey, instanceID)
	if !ok {
		return ""
	}
	return hex.EncodeToString(sig)
}

func (p *Plugin) verifyPostActionSignature(issueKey, instanceID, signature string) bool {
	if signature == "" {
		return false
	}

	provided, err := hex.DecodeString(signature)
	if err != nil {
		return false
	}

	expected, ok := p.computePostActionSignature(issueKey, instanceID)
	if !ok {
		return false
	}

	return hmac.Equal(expected, provided)
}

const (
	assigneeField            = "assignee"
	labelsField              = "labels"
	statusField              = "status"
	reporterField            = "reporter"
	priorityField            = "priority"
	descriptionField         = "description"
	resolutionField          = "resolution"
	securityLevelField       = "security"
	createdCommentEvent      = "event_created_comment"
	notificationTypeReporter = "reporter"
	notificationTypeWatching = "watching"
	jiraUserName             = "Name"
	jiraUserAccountID        = "AccountID"
	headerMattermostUserID   = "Mattermost-User-ID"
	instanceIDQueryParam     = "instance_id"
	fieldValueQueryParam     = "fieldValue"
	projectKeyQueryParam     = "project_key"

	QueryParamInstanceID = "instance_id"
	QueryParamProjectID  = "project_id"

	expandValueGroups = "groups"

	teamFieldSchema            = "com.atlassian.jira.plugin.system.customfieldtypes:atlassian-team"
	teamAdvancedRoadmapsSchema = "com.atlassian.teams:rm-team-custom-field-team"
	teamAdvancedRoadmapsDC     = "com.atlassian.teams:rm-teams-custom-field-team"
)

type CreateMetaInfo struct {
	*jira.CreateMetaInfo
	IssueTypesWithStatuses []*IssueTypeWithStatuses `json:"issue_types_with_statuses"`
}

func makePost(userID, channelID, message string) *model.Post {
	return &model.Post{
		UserId:    userID,
		ChannelId: channelID,
		Message:   message,
	}
}

type postActionContext struct {
	authenticatedUserID string
	channelID           string
	issueKey            string
	instanceID          string
	postID              string
}

func decodePostActionRequest(r *http.Request) (string, model.PostActionIntegrationRequest, int, error) {
	authenticatedUserID := strings.TrimSpace(r.Header.Get(headerMattermostUserID))
	if authenticatedUserID == "" {
		return "", model.PostActionIntegrationRequest{}, http.StatusUnauthorized, errors.New("missing Mattermost-User-ID header")
	}

	var requestData model.PostActionIntegrationRequest
	if err := json.NewDecoder(r.Body).Decode(&requestData); err != nil {
		return "", model.PostActionIntegrationRequest{}, http.StatusBadRequest, errors.Wrap(err, "unmarshall the body")
	}

	return authenticatedUserID, requestData, 0, nil
}

func (p *Plugin) buildPostActionContext(authenticatedUserID string, requestData model.PostActionIntegrationRequest, requireStoredPost bool) (*postActionContext, int, string) {
	jiraBotID := p.getUserID()
	channelID := requestData.ChannelId
	postID := strings.TrimSpace(requestData.PostId)
	if postID == "" {
		return nil, http.StatusBadRequest, "missing post id"
	}

	val := requestData.Context["issue_key"]
	issueKeyValue, ok := val.(string)
	if !ok {
		return nil, http.StatusInternalServerError, "No issue key was found in context data"
	}

	rawIssueKey := strings.TrimSpace(issueKeyValue)
	normalizedIssueKey := strings.ToUpper(rawIssueKey)
	if !issueKeyRegexp.MatchString(normalizedIssueKey) && !issueIDRegexp.MatchString(rawIssueKey) {
		return nil, http.StatusBadRequest, "invalid issue key"
	}

	val = requestData.Context["instance_id"]
	instanceID, ok := val.(string)
	if !ok {
		return nil, http.StatusInternalServerError, "No instance id was found in context data"
	}
	instanceID = strings.TrimSpace(instanceID)

	signature, _ := requestData.Context["action_signature"].(string)
	hasValidSignature := p.verifyPostActionSignature(rawIssueKey, instanceID, signature)
	allowMissingPost := hasValidSignature && !requireStoredPost

	originalPost, appErr := p.client.Post.GetPost(postID)
	if appErr != nil || originalPost == nil {
		if !allowMissingPost {
			return nil, http.StatusNotFound, "post not found"
		}
	} else {
		if originalPost.UserId != jiraBotID {
			return nil, http.StatusUnauthorized, "user not authorized"
		}

		if originalPost.ChannelId != channelID {
			return nil, http.StatusBadRequest, "channel mismatch"
		}
	}

	if originalPost == nil {
		if channelID == "" {
			return nil, http.StatusBadRequest, "missing channel id"
		}

		if _, err := p.client.Channel.GetMember(channelID, authenticatedUserID); err != nil {
			return nil, http.StatusUnauthorized, "user not authorized"
		}
	}

	if requestData.UserId != "" && requestData.UserId != authenticatedUserID {
		p.client.Log.Warn("post action payload user mismatch",
			"header_user_id", authenticatedUserID,
			"payload_user_id", requestData.UserId)
	}

	return &postActionContext{
		authenticatedUserID: authenticatedUserID,
		channelID:           channelID,
		issueKey:            normalizedIssueKey,
		instanceID:          instanceID,
		postID:              postID,
	}, 0, ""
}

func (p *Plugin) httpShareIssuePublicly(w http.ResponseWriter, r *http.Request) (int, error) {
	authenticatedUserID, requestData, status, err := decodePostActionRequest(r)
	if err != nil {
		return respondErr(w, status, err)
	}

	jiraBotID := p.getUserID()
	ctx, status, errMsg := p.buildPostActionContext(authenticatedUserID, requestData, false)
	if errMsg != "" {
		return p.respondErrWithFeedback(authenticatedUserID, makePost(jiraBotID, requestData.ChannelId, errMsg), w, status)
	}

	_, instance, connection, err := p.getClient(types.ID(ctx.instanceID), types.ID(ctx.authenticatedUserID))
	if err != nil {
		return p.respondErrWithFeedback(ctx.authenticatedUserID, makePost(jiraBotID, ctx.channelID,
			"No connection could be loaded with given params"), w, http.StatusInternalServerError)
	}

	attachment, err := p.getIssueAsSlackAttachment(instance, connection, ctx.issueKey, false)
	if err != nil {
		return p.respondErrWithFeedback(ctx.authenticatedUserID, makePost(jiraBotID, ctx.channelID,
			"Could not get issue as slack attachment"), w, http.StatusInternalServerError)
	}

	post := &model.Post{
		UserId:    ctx.authenticatedUserID,
		ChannelId: ctx.channelID,
	}
	post.AddProp("attachments", attachment)

	err = p.client.Post.CreatePost(post)
	if err != nil {
		return respondErr(w, http.StatusInternalServerError,
			errors.WithMessage(err, "failed to create notification post"))
	}

	p.client.Post.DeleteEphemeralPost(ctx.authenticatedUserID, ctx.postID)

	return respondJSON(w, map[string]string{
		statusField: "OK",
	})
}

func (p *Plugin) httpTransitionIssuePostAction(w http.ResponseWriter, r *http.Request) (int, error) {
	authenticatedUserID, requestData, status, err := decodePostActionRequest(r)
	if err != nil {
		return respondErr(w, status, err)
	}

	jiraBotID := p.getUserID()
	ctx, status, errMsg := p.buildPostActionContext(authenticatedUserID, requestData, false)
	if errMsg != "" {
		return p.respondErrWithFeedback(authenticatedUserID, makePost(jiraBotID, requestData.ChannelId, errMsg), w, status)
	}

	val := requestData.Context["selected_option"]
	toState, ok := val.(string)
	if !ok {
		return p.respondErrWithFeedback(ctx.authenticatedUserID, makePost(jiraBotID, ctx.channelID,
			"No transition option was found in context data"), w, http.StatusInternalServerError)
	}

	_, err = p.TransitionIssue(&InTransitionIssue{
		mattermostUserID: types.ID(ctx.authenticatedUserID),
		InstanceID:       types.ID(ctx.instanceID),
		IssueKey:         ctx.issueKey,
		ToState:          toState,
	})
	if err != nil {
		p.client.Post.SendEphemeralPost(ctx.authenticatedUserID, makePost(jiraBotID, ctx.channelID, "Failed to transition this issue."))
		return respondErr(w, http.StatusInternalServerError, err)
	}

	return respondJSON(w, map[string]string{
		statusField: "OK",
	})
}

func (p *Plugin) respondErrWithFeedback(mattermostUserID string, post *model.Post, w http.ResponseWriter, status int) (int, error) {
	p.client.Post.SendEphemeralPost(mattermostUserID, post)
	return respondErr(w, status, errors.New(post.Message))
}

type InCreateIssue struct {
	mattermostUserID         types.ID
	InstanceID               types.ID         `json:"instance_id"`
	RequiredFieldsNotCovered [][]string       `json:"required_fields_not_covered"`
	PostID                   string           `json:"post_id"`
	CurrentTeam              string           `json:"current_team"`
	ChannelID                string           `json:"channel_id"`
	Fields                   jira.IssueFields `json:"fields"`
}

func (p *Plugin) httpCreateIssue(w http.ResponseWriter, r *http.Request) (int, error) {
	in := InCreateIssue{}
	err := json.NewDecoder(r.Body).Decode(&in)
	if err != nil {
		return respondErr(w, http.StatusBadRequest,
			errors.WithMessage(err, "failed to decode incoming request"))
	}

	in.mattermostUserID = types.ID(r.Header.Get("Mattermost-User-Id"))
	created, statusCode, err := p.CreateIssue(&in)
	if err != nil {
		return respondErr(w, statusCode, err)
	}

	return respondJSON(w, created)
}

func (p *Plugin) CreateIssue(in *InCreateIssue) (*jira.Issue, int, error) {
	client, instance, connection, err := p.getClient(in.InstanceID, in.mattermostUserID)
	if err != nil {
		return nil, http.StatusInternalServerError, errors.WithMessage(err, "failed to get client")
	}

	var post *model.Post

	// If this issue is attached to a post, lets add a permalink to the post in the Jira Description
	if in.PostID != "" {
		post, err = p.client.Post.GetPost(in.PostID)
		if err != nil {
			return nil, http.StatusInternalServerError, errors.WithMessage(err, "failed to load post "+in.PostID)
		}
		if post == nil {
			return nil, http.StatusNotFound, errors.New("failed to load post " + in.PostID + ": not found")
		}
		permalink := getPermaLink(instance, in.PostID, in.CurrentTeam)

		if len(in.Fields.Description) > 0 {
			in.Fields.Description += fmt.Sprintf("\n\n_Issue created from a [message in Mattermost|%v]_.", permalink)
		} else {
			in.Fields.Description = fmt.Sprintf("_Issue created from a [message in Mattermost|%v]_.", permalink)
		}
	}

	rootID := in.PostID
	if post != nil && post.RootId != "" {
		// the original post was a reply
		rootID = post.RootId
	}

	issue := &jira.Issue{
		Fields: &in.Fields,
	}

	issue.Fields = preProcessTeamFields(issue.Fields, p.getTeamFieldKeys(in.InstanceID))

	channelID := in.ChannelID
	if post != nil {
		channelID = post.ChannelId
	}

	if channelID == "" {
		return nil, http.StatusBadRequest, errors.New("either post_id or channel_id must be provided")
	}

	if _, err = p.client.Channel.GetMember(channelID, in.mattermostUserID.String()); err != nil {
		return nil, http.StatusForbidden, errors.New("User does not have access to this channel")
	}

	for i, notCovered := range in.RequiredFieldsNotCovered {
		// First position in the slice is the key value (shouldn't change, regardless of localization)
		if strings.ToLower(notCovered[0]) == reporterField {
			requiredFieldsNotCovered := in.RequiredFieldsNotCovered[:i]
			if i+1 < len(in.RequiredFieldsNotCovered) {
				requiredFieldsNotCovered = append(requiredFieldsNotCovered,
					in.RequiredFieldsNotCovered[i+1:]...)
			}
			in.RequiredFieldsNotCovered = requiredFieldsNotCovered

			if instance.Common().Type == ServerInstanceType {
				issue.Fields.Reporter = &connection.User
			}
			break
		}
	}

	project, err := client.GetProject(issue.Fields.Project.Key)
	if err != nil {
		return nil, http.StatusInternalServerError, errors.WithMessagef(err, "failed to get project %q", issue.Fields.Project.Key)
	}

	if len(in.RequiredFieldsNotCovered) > 0 {
		createURL := MakeCreateIssueURL(instance, project, issue)

		message := "The project you tried to create an issue for has **required fields** this plugin does not yet support:"

		var fieldsString string
		for _, v := range in.RequiredFieldsNotCovered {
			// Second position in the slice is the localized name of that key.
			fieldsString += fmt.Sprintf("- %+v\n", v[1])
		}

		reply := &model.Post{
			Message:   fmt.Sprintf("[Please create your Jira issue manually](%v). %v\n%v", createURL, message, fieldsString),
			ChannelId: channelID,
			RootId:    rootID,
			UserId:    instance.Common().getConfig().botUserID,
		}
		p.client.Post.SendEphemeralPost(in.mattermostUserID.String(), reply)
		return nil, http.StatusForbidden, errors.Errorf("issue can not be created via API: %s", message)
	}

	created, err := client.CreateIssue(issue)
	if err != nil {
		// if have an error and Jira tells us there are required fields send user
		// link to jira with fields already filled in.  Note the user will also see
		// these errors in Jira.
		// Note that RequiredFieldsNotCovered is also empty
		if strings.Contains(err.Error(), "is required.") {
			message := fmt.Sprintf("Failed to create issue. Your Jira project requires fields the plugin does not yet support. "+
				"[Please create your Jira issue manually](%s) or contact your Jira administrator.\n%v",
				MakeCreateIssueURL(instance, project, issue),
				err)

			p.client.Post.SendEphemeralPost(in.mattermostUserID.String(), &model.Post{
				Message:   message,
				ChannelId: channelID,
				RootId:    rootID,
				UserId:    instance.Common().getConfig().botUserID,
			})
			return nil, http.StatusForbidden, errors.Errorf("issue can not be created via API: %s", message)
		}

		return nil, http.StatusInternalServerError, errors.WithMessage(err, "failed to create issue")
	}

	// Reply with an ephemeral post with the Jira issue formatted as slack attachment.
	msg := fmt.Sprintf("Created Jira issue [%s](%s/browse/%s)", created.Key, instance.GetJiraBaseURL(), created.Key)

	reply := &model.Post{
		Message:   msg,
		ChannelId: channelID,
		RootId:    rootID,
		UserId:    instance.Common().getConfig().botUserID,
	}

	attachment, err := instance.Common().getIssueAsSlackAttachment(instance, connection, created.Key, true)
	if err != nil {
		return nil, http.StatusInternalServerError, errors.WithMessage(err, "failed to create notification post "+in.PostID)
	}

	reply.AddProp("attachments", attachment)
	p.client.Post.SendEphemeralPost(in.mattermostUserID.String(), reply)

	// Fetching issue details as Jira only returns the issue id and issue key at the time of
	// issue creation. We will not have issue summary in the creation response.
	createdIssue, err := client.GetIssue(created.Key, nil)
	if err != nil {
		return nil, http.StatusInternalServerError, errors.WithMessage(err, "failed to fetch issue details "+created.Key)
	}
	p.UpdateUserDefaults(in.mattermostUserID, in.InstanceID, &SavedFieldValues{
		ProjectKey: project.Key,
		IssueType:  issue.Fields.Type.ID,
	})

	// Create a public post for all the channel members
	publicReply := &model.Post{
		Message:   fmt.Sprintf("Created a Jira issue: %s", mdKeySummaryLink(createdIssue, instance)),
		ChannelId: channelID,
		RootId:    rootID,
		UserId:    in.mattermostUserID.String(),
	}
	err = p.client.Post.CreatePost(publicReply)
	if err != nil {
		return nil, http.StatusInternalServerError, errors.WithMessage(err, "failed to create notification post "+in.PostID)
	}

	if post != nil && len(post.FileIds) > 0 {
		go func() {
			conf := instance.Common().getConfig()
			for _, fileID := range post.FileIds {
				mattermostName, _, _, err := client.AddAttachment(*p.client, created.ID, fileID, conf.maxAttachmentSize)
				if err != nil {
					notifyOnFailedAttachment(instance, in.mattermostUserID.String(), created.Key, err, "file: %s", mattermostName)
				}
			}
		}()
	}

	return createdIssue, http.StatusOK, nil
}

// Extract the "id" value from any Team field custom map and replace it
// with a plain string, since Jira expects the field value directly.
func preProcessTeamFields(fields *jira.IssueFields, teamFieldKeys map[string]struct{}) *jira.IssueFields {
	if fields == nil || len(teamFieldKeys) == 0 {
		return fields
	}

	for key, raw := range fields.Unknowns {
		if _, ok := teamFieldKeys[strings.ToLower(key)]; !ok {
			continue
		}

		if m, ok := raw.(map[string]interface{}); ok {
			if id, ok := m["id"].(string); ok {
				fields.Unknowns[key] = id
			}
		}
	}

	return fields
}

func (p *Plugin) httpGetCreateIssueMetadataForProjects(w http.ResponseWriter, r *http.Request) (int, error) {
	mattermostUserID := r.Header.Get("Mattermost-User-Id")
	projectKeys := r.FormValue("project-keys")
	if projectKeys == "" {
		return respondErr(w, http.StatusBadRequest,
			errors.New("project-keys query param is required"))
	}

	instanceID := r.FormValue("instance_id")

	cimd, err := p.GetCreateIssueMetadataForProjects(types.ID(instanceID), types.ID(mattermostUserID), projectKeys)
	if err != nil {
		return respondErr(w, http.StatusInternalServerError, err)
	}

	if len(cimd.Projects) == 0 {
		return respondJSON(w, map[string]interface{}{
			"error": "You do not have permission to create issues in that project. Please contact your Jira admin.",
		})
	}

	return respondJSON(w, cimd)
}

func (p *Plugin) GetCreateIssueMetadataForProjects(instanceID, mattermostUserID types.ID, projectKeys string) (*CreateMetaInfo, error) {
	client, _, _, err := p.getClient(instanceID, mattermostUserID)
	if err != nil {
		return nil, err
	}

	projectStatuses, err := client.ListProjectStatuses(projectKeys)
	if err != nil {
		return nil, err
	}

	metaInfo, err := client.GetCreateMetaInfo(p.API, &jira.GetQueryOptions{
		Expand:      "projects.issuetypes.fields",
		ProjectKeys: projectKeys,
	})
	if err != nil {
		return nil, err
	}

	teamFieldKeys := injectTeamAllowedValues(metaInfo, p.conf.TeamIDList)
	if len(teamFieldKeys) > 0 {
		p.cacheTeamFieldKeys(instanceID, teamFieldKeys)
	}

	return &CreateMetaInfo{
		metaInfo,
		projectStatuses,
	}, nil
}

// isTeamFieldSchema returns true if the schema custom type is a known team field
func isTeamFieldSchema(customType string) bool {
	return customType == teamFieldSchema ||
		customType == teamAdvancedRoadmapsSchema ||
		customType == teamAdvancedRoadmapsDC
}

// The go-jira package does not support the Team field by default,
// and the Jira API does not include Team data in the issue metadata.
// Therefore, we need to manually inject the allowed Team values into the fields.
func injectTeamAllowedValues(metaInfo *jira.CreateMetaInfo, teamIDList []TeamList) []string {
	allowedValues := make([]map[string]string, 0, len(teamIDList))
	for _, team := range teamIDList {
		allowedValues = append(allowedValues, map[string]string{
			"id":    team.ID,
			"name":  team.Name,
			"value": team.Name,
		})
	}

	foundKeys := map[string]struct{}{}

	for _, project := range metaInfo.Projects {
		for _, issueType := range project.IssueTypes {
			for key, rawField := range issueType.Fields {
				fieldMap, ok := rawField.(map[string]any)
				if !ok {
					continue
				}

				schemaRaw, ok := fieldMap["schema"].(map[string]any)
				if !ok {
					continue
				}

				customType, _ := schemaRaw["custom"].(string)
				if !isTeamFieldSchema(customType) {
					continue
				}

				lowerKey := strings.ToLower(key)
				foundKeys[lowerKey] = struct{}{}

				if len(allowedValues) > 0 {
					fieldMap["allowedValues"] = allowedValues
				}
				issueType.Fields[key] = fieldMap
			}
		}
	}

	result := make([]string, 0, len(foundKeys))
	for key := range foundKeys {
		result = append(result, key)
	}

	return result
}

func (p *Plugin) httpGetTeamFields(w http.ResponseWriter, r *http.Request) (int, error) {
	if r.Method != http.MethodGet {
		return http.StatusMethodNotAllowed, fmt.Errorf("request: %s is not allowed, must be GET", r.Method)
	}

	mattermostUserID := r.Header.Get(headerMattermostUserID)
	if mattermostUserID == "" {
		return http.StatusUnauthorized, errors.New("not authorized")
	}

	instanceID := r.FormValue(instanceIDQueryParam)
	fieldValue := r.FormValue(fieldValueQueryParam)

	if instanceID != "" {
		client, _, _, err := p.getClient(types.ID(instanceID), types.ID(mattermostUserID))
		if err == nil {
			p.discoverTeamFieldKeys(types.ID(instanceID), client)

			teamFieldKeys := p.getTeamFieldKeys(types.ID(instanceID))
			sortedKeys := make([]string, 0, len(teamFieldKeys))
			for key := range teamFieldKeys {
				sortedKeys = append(sortedKeys, key)
			}
			sort.Strings(sortedKeys)

			for _, fieldName := range sortedKeys {
				suggestions, apiErr := client.SearchAutoCompleteFields(map[string]string{
					"fieldName":  fmt.Sprintf("cf[%s]", strings.TrimPrefix(fieldName, "customfield_")),
					"fieldValue": fieldValue,
				})
				if apiErr != nil {
					p.client.Log.Debug("Failed to auto-discover team fields, trying next key", "field", fieldName, "error", apiErr.Error())
					continue
				}
				if suggestions != nil && len(suggestions.Results) > 0 {
					teamList := make([]TeamList, 0, len(suggestions.Results))
					for _, result := range suggestions.Results {
						teamList = append(teamList, TeamList{
							Name: result.DisplayName,
							ID:   result.Value,
						})
					}
					return respondJSON(w, teamList)
				}
			}
		}
	}

	// Phase 2: Fall back to the manually configured team list from plugin settings.
	teamList := p.conf.TeamIDList
	if teamList == nil {
		teamList = make([]TeamList, 0)
	}

	if fieldValue != "" {
		filtered := make([]TeamList, 0)
		lowerSearch := strings.ToLower(fieldValue)
		for _, team := range teamList {
			if strings.Contains(strings.ToLower(team.Name), lowerSearch) {
				filtered = append(filtered, team)
			}
		}
		teamList = filtered
	}

	return respondJSON(w, teamList)
}

type Sprint struct {
	ID    int    `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"`
}

type SprintSearchResult struct {
	MaxResults int      `json:"maxResults"`
	StartAt    int      `json:"startAt"`
	IsLast     bool     `json:"isLast"`
	Values     []Sprint `json:"values"`
}

type Board struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type BoardSearchResult struct {
	MaxResults int     `json:"maxResults"`
	StartAt    int     `json:"startAt"`
	IsLast     bool    `json:"isLast"`
	Values     []Board `json:"values"`
}

func (p *Plugin) httpGetSprints(w http.ResponseWriter, r *http.Request) (int, error) {
	if r.Method != http.MethodGet {
		return respondErr(w, http.StatusMethodNotAllowed, fmt.Errorf("request: %s is not allowed, must be GET", r.Method))
	}

	mattermostUserID := r.Header.Get(headerMattermostUserID)
	if mattermostUserID == "" {
		return respondErr(w, http.StatusUnauthorized, errors.New("not authorized"))
	}

	instanceID := r.FormValue(instanceIDQueryParam)
	if instanceID == "" {
		return respondErr(w, http.StatusBadRequest, errors.New("instance_id is required"))
	}
	projectKey := r.FormValue(projectKeyQueryParam)
	if projectKey == "" {
		return respondErr(w, http.StatusBadRequest, errors.New("project_key is required"))
	}

	client, _, _, err := p.getClient(types.ID(instanceID), types.ID(mattermostUserID))
	if err != nil {
		return respondErr(w, http.StatusInternalServerError, err)
	}

	var allBoards []Board
	boardStartAt := 0
	for {
		boardParams := map[string]string{
			"projectKeyOrId": projectKey,
			"startAt":        strconv.Itoa(boardStartAt),
		}
		var boardResult BoardSearchResult
		if err := client.RESTGetRaw("rest/agile/1.0/board", boardParams, &boardResult); err != nil {
			p.client.Log.Warn("Failed to get boards for project, returning empty sprint list", "project", projectKey, "error", err.Error())
			break
		}
		allBoards = append(allBoards, boardResult.Values...)
		if boardResult.IsLast || len(boardResult.Values) == 0 {
			break
		}
		boardStartAt += len(boardResult.Values)
	}

	allSprints := make([]Sprint, 0)
	seenSprints := make(map[int]bool)

	for _, board := range allBoards {
		endpoint := fmt.Sprintf("rest/agile/1.0/board/%d/sprint", board.ID)
		sprintStartAt := 0
		for {
			sprintParams := map[string]string{
				"state":   "active,future",
				"startAt": strconv.Itoa(sprintStartAt),
			}
			var sprintResult SprintSearchResult
			if err := client.RESTGetRaw(endpoint, sprintParams, &sprintResult); err != nil {
				p.client.Log.Debug("Failed to get sprints for board", "board", board.ID, "error", err.Error())
				break
			}

			for _, sprint := range sprintResult.Values {
				if !seenSprints[sprint.ID] {
					seenSprints[sprint.ID] = true
					allSprints = append(allSprints, sprint)
				}
			}

			if sprintResult.IsLast || len(sprintResult.Values) == 0 {
				break
			}
			sprintStartAt += len(sprintResult.Values)
		}
	}

	jsonResponse, err := json.Marshal(allSprints)
	if err != nil {
		return respondErr(w, http.StatusInternalServerError, errors.WithMessage(err, "failed to marshal sprints"))
	}

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(jsonResponse)

	return http.StatusOK, nil
}

func (p *Plugin) httpGetSprintByID(w http.ResponseWriter, r *http.Request) (int, error) {
	if r.Method != http.MethodGet {
		return respondErr(w, http.StatusMethodNotAllowed, fmt.Errorf("request: %s is not allowed, must be GET", r.Method))
	}

	mattermostUserID := r.Header.Get(headerMattermostUserID)
	if mattermostUserID == "" {
		return respondErr(w, http.StatusUnauthorized, errors.New("not authorized"))
	}

	instanceID := r.FormValue(instanceIDQueryParam)
	if instanceID == "" {
		return respondErr(w, http.StatusBadRequest, errors.New("instance_id is required"))
	}
	sprintID := r.FormValue("sprint_id")
	if sprintID == "" {
		return respondErr(w, http.StatusBadRequest, errors.New("sprint_id is required"))
	}
	if _, err := strconv.Atoi(sprintID); err != nil {
		return respondErr(w, http.StatusBadRequest, errors.New("sprint_id must be numeric"))
	}

	client, _, _, err := p.getClient(types.ID(instanceID), types.ID(mattermostUserID))
	if err != nil {
		return respondErr(w, http.StatusInternalServerError, err)
	}

	endpoint := fmt.Sprintf("rest/agile/1.0/sprint/%s", sprintID)
	var sprint Sprint
	if err := client.RESTGetRaw(endpoint, nil, &sprint); err != nil {
		return respondErr(w, http.StatusInternalServerError, errors.WithMessage(err, "failed to get sprint"))
	}

	jsonResponse, err := json.Marshal(sprint)
	if err != nil {
		return respondErr(w, http.StatusInternalServerError, errors.WithMessage(err, "failed to marshal sprint"))
	}

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(jsonResponse)

	return http.StatusOK, nil
}

func (p *Plugin) httpGetCommentVisibilityFields(w http.ResponseWriter, r *http.Request) (int, error) {
	if r.Method != http.MethodGet {
		return http.StatusMethodNotAllowed, fmt.Errorf("Request: %s is not allowed, must be GET", r.Method)
	}

	mattermostUserID := r.Header.Get(headerMattermostUserID)
	if mattermostUserID == "" {
		return http.StatusUnauthorized, errors.New("not authorized")
	}

	instanceID := r.FormValue(instanceIDQueryParam)
	client, instance, connection, err := p.getClient(types.ID(instanceID), types.ID(mattermostUserID))
	if err != nil {
		return http.StatusInternalServerError, err
	}

	params := map[string]string{
		"fieldValue": r.FormValue(fieldValueQueryParam),
		"expand":     expandValueGroups,
		"accountId":  connection.AccountID,
	}

	switch instance.Common().Type {
	case CloudOAuthInstanceType:
		params["accountId"] = connection.AccountID
	case ServerInstanceType:
		var user *jira.User
		user, err = client.GetSelf()
		if err != nil {
			p.client.Log.Error("Error getting self user from client", "error", err)
		}

		params["key"] = user.Key
	}

	response, err := client.GetUserVisibilityGroups(params)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	if response == nil {
		return http.StatusInternalServerError, errors.New("failed to return the response")
	}

	jsonResponse, err := json.Marshal(response)
	if err != nil {
		return http.StatusInternalServerError, errors.WithMessage(err, "failed to marshal the response")
	}

	w.Header().Set("Content-Type", "application/json")
	if _, err = w.Write(jsonResponse); err != nil {
		return http.StatusInternalServerError, errors.WithMessage(err, "failed to write the response")
	}
	return http.StatusOK, nil
}

func (p *Plugin) httpGetSearchIssues(w http.ResponseWriter, r *http.Request) (int, error) {
	mattermostUserID := r.Header.Get("Mattermost-User-Id")
	instanceID := r.FormValue("instance_id")
	q := r.FormValue("q")
	jqlString := r.FormValue("jql")
	fieldsStr := r.FormValue("fields")
	limitStr := r.FormValue("limit")

	result, err := p.GetSearchIssues(types.ID(instanceID), types.ID(mattermostUserID), q, jqlString, fieldsStr, limitStr)
	if err != nil {
		return respondErr(w, http.StatusInternalServerError, err)
	}
	return respondJSON(w, result)
}

func (p *Plugin) GetSearchIssues(instanceID, mattermostUserID types.ID, q, jqlString, fieldsStr, limitStr string) ([]jira.Issue, error) {
	client, _, _, err := p.getClient(instanceID, mattermostUserID)
	if err != nil {
		return nil, err
	}

	if len(fieldsStr) == 0 {
		fieldsStr = "key,summary"
	}
	if len(jqlString) == 0 {
		q = strings.TrimSpace(q)
		if len(q) == 0 {
			jqlString = "updated >= -4w ORDER BY updated DESC"
		} else {
			escaped := strings.ReplaceAll(q, `\`, `\\`)
			escaped = strings.ReplaceAll(escaped, `"`, `\"`)
			jqlString = fmt.Sprintf(`text ~ "%s" OR text ~ "%s*"`, escaped, escaped)
		}
	}

	limit := 50
	if len(limitStr) > 0 {
		parsedLimit, parseErr := strconv.Atoi(limitStr)
		if parseErr == nil {
			limit = parsedLimit
		}
	}

	fields := strings.Split(fieldsStr, ",")

	var exact *jira.Issue
	var wg sync.WaitGroup
	if reJiraIssueKey.MatchString(q) {
		wg.Add(1)
		go func() {
			exact, _ = client.GetIssue(q, &jira.GetQueryOptions{Fields: fieldsStr})
			wg.Done()
		}()
	}

	var found []jira.Issue
	wg.Add(1)
	go func() {
		defer wg.Done()
		found, _ = client.SearchIssues(jqlString, &jira.SearchOptions{
			MaxResults: limit,
			Fields:     fields,
		})
	}()

	wg.Wait()

	result := []jira.Issue{}
	if exact != nil {
		result = append(result, *exact)
	}

	result = append(result, found...)

	return result, nil
}

type OutProjectMetadata struct {
	Projects          []utils.ReactSelectOption            `json:"projects"`
	IssuesPerProjects map[string][]utils.ReactSelectOption `json:"issues_per_project"`
	SavedFieldValues  *SavedFieldValues                    `json:"saved_field_values,omitempty"`
}

func (p *Plugin) httpGetJiraProjectMetadata(w http.ResponseWriter, r *http.Request) (int, error) {
	mattermostUserID := r.Header.Get("Mattermost-User-Id")
	instanceID := r.FormValue("instance_id")

	plist, connection, err := p.ListJiraProjects(types.ID(instanceID), types.ID(mattermostUserID), true)
	if err != nil {
		// Getting the issue Types separately only when the status code returned is 400
		if !strings.Contains(err.Error(), "400") {
			return respondErr(w, http.StatusInternalServerError,
				errors.WithMessage(err, "failed to GetProjectMetadata"))
		}

		plist, connection, err = p.ListJiraProjects(types.ID(instanceID), types.ID(mattermostUserID), false)
		if err != nil {
			return respondErr(w, http.StatusInternalServerError,
				errors.WithMessage(err, "failed to get the list of Jira Projects"))
		}

		var projectList jira.ProjectList
		for _, prj := range plist {
			issueTypeList, iErr := p.GetIssueTypes(types.ID(instanceID), types.ID(mattermostUserID), prj.ID)
			if iErr != nil {
				p.client.Log.Debug("Failed to get issue types for project.", "ProjectKey", prj.Key, "Error", iErr.Error())
				continue
			}
			prj.IssueTypes = issueTypeList
			projectList = append(projectList, prj)
		}
		plist = projectList
	}

	if len(plist) == 0 {
		_, err = respondJSON(w, map[string]interface{}{
			"error": "You do not have permission to create issues in any projects. Please contact your Jira admin.",
		})
		if err != nil {
			return respondErr(w, http.StatusInternalServerError,
				errors.WithMessage(err, "failed to create response"))
		}
	}

	projects := []utils.ReactSelectOption{}
	issues := map[string][]utils.ReactSelectOption{}
	for _, prj := range plist {
		projects = append(projects, utils.ReactSelectOption{
			Value: prj.Key,
			Label: prj.Name,
		})
		issueTypes := []utils.ReactSelectOption{}
		for _, issue := range prj.IssueTypes {
			if issue.Subtask {
				continue
			}
			issueTypes = append(issueTypes, utils.ReactSelectOption{
				Value: issue.ID,
				Label: issue.Name,
			})
		}
		issues[prj.Key] = issueTypes
	}

	return respondJSON(w, OutProjectMetadata{
		Projects:          projects,
		IssuesPerProjects: issues,
		SavedFieldValues:  connection.SavedFieldValues,
	})
}

func (p *Plugin) ListJiraProjects(instanceID, mattermostUserID types.ID, expandIssueTypes bool) (jira.ProjectList, *Connection, error) {
	client, _, connection, err := p.getClient(instanceID, mattermostUserID)
	if err != nil {
		return nil, nil, err
	}
	plist, err := client.ListProjects("", -1, expandIssueTypes)
	if err != nil {
		return nil, nil, err
	}
	return plist, connection, nil
}

func (p *Plugin) GetIssueTypes(instanceID, mattermostUserID types.ID, projectID string) ([]jira.IssueType, error) {
	client, _, _, err := p.getClient(instanceID, mattermostUserID)
	if err != nil {
		return nil, err
	}

	issueTypes, err := client.GetIssueTypes(projectID)
	if err != nil {
		return nil, err
	}

	return issueTypes, nil
}

var reJiraIssueKey = regexp.MustCompile(`^([[:alnum:]]+)-([[:digit:]]+)$`)

func (p *Plugin) httpAttachCommentToIssue(w http.ResponseWriter, r *http.Request) (int, error) {
	in := InAttachCommentToIssue{}
	err := json.NewDecoder(r.Body).Decode(&in)
	if err != nil {
		return respondErr(w, http.StatusBadRequest,
			errors.WithMessage(err, "failed to decode incoming request"))
	}

	in.mattermostUserID = types.ID(r.Header.Get("Mattermost-User-Id"))
	added, statusCode, err := p.AttachCommentToIssue(&in)
	if err != nil {
		return respondErr(w, statusCode, errors.WithMessage(err, "failed to attach comment to issue"))
	}

	return respondJSON(w, added)
}

type InAttachCommentToIssue struct {
	mattermostUserID types.ID
	InstanceID       types.ID `json:"instance_id"`
	PostID           string   `json:"post_id"`
	CurrentTeam      string   `json:"current_team"`
	IssueKey         string   `json:"issueKey"`
}

func (p *Plugin) AttachCommentToIssue(in *InAttachCommentToIssue) (*jira.Comment, int, error) {
	client, instance, connection, err := p.getClient(in.InstanceID, in.mattermostUserID)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}

	// Lets add a permalink to the post in the Jira Description
	post, err := p.client.Post.GetPost(in.PostID)
	if err != nil {
		return nil, http.StatusInternalServerError, errors.WithMessage(err, "failed to load post "+in.PostID)
	}
	if post == nil {
		return nil, http.StatusNotFound, errors.New("failed to load post " + in.PostID + ": not found")
	}

	_, err = p.client.Channel.GetMember(post.ChannelId, in.mattermostUserID.String())
	if err != nil {
		return nil, http.StatusForbidden, errors.New("User does not have access to this post")
	}

	commentUser, err := p.client.User.Get(post.UserId)
	if err != nil {
		return nil, http.StatusNotFound, errors.New("failed to load post.UserID " + post.UserId + ": not found")
	}

	permalink := getPermaLink(instance, in.PostID, in.CurrentTeam)

	permalinkMessage := fmt.Sprintf("*@%s attached a* [message|%s] *from @%s*\n", connection.DisplayName, permalink, commentUser.Username)

	jiraComment := jira.Comment{
		Body: permalinkMessage + post.Message,
	}

	added, err := client.AddComment(in.IssueKey, &jiraComment)
	if err != nil {
		if isCommentPermissionError(err) {
			return nil, http.StatusForbidden, errCommentPermission
		}

		// The error was not a permissions error; it was unanticipated. Return it to the client.
		return nil, http.StatusInternalServerError, errors.WithMessage(err, "failed to attach the comment, postId: "+in.PostID)
	}

	go func() {
		conf := instance.Common().getConfig()
		extraText := ""
		for _, fileID := range post.FileIds {
			mattermostName, jiraName, mime, e := client.AddAttachment(*p.client, in.IssueKey, fileID, conf.maxAttachmentSize)
			if e != nil {
				notifyOnFailedAttachment(instance, in.mattermostUserID.String(), in.IssueKey, e, "file: %s", mattermostName)
				continue
			}
			if isImageMIME(mime) || isEmbbedableMIME(mime) {
				extraText += "\n\nAttachment: !" + jiraName + "!"
			} else {
				extraText += "\n\nAttachment: [^" + jiraName + "]"
			}
		}
		if extraText == "" {
			return
		}

		jiraComment.ID = added.ID
		jiraComment.Body += extraText
		_, err = client.UpdateComment(in.IssueKey, &jiraComment)
		if err != nil {
			notifyOnFailedAttachment(instance, in.mattermostUserID.String(), in.IssueKey, err, "failed to completely update comment with attachments")
		}
	}()

	rootID := in.PostID
	if post.RootId != "" {
		// the original post was a reply
		rootID = post.RootId
	}

	p.UpdateUserDefaults(in.mattermostUserID, in.InstanceID, nil)

	msg := fmt.Sprintf("Message attached to [%s](%s/browse/%s)", in.IssueKey, instance.GetJiraBaseURL(), in.IssueKey)

	// Reply to the post with the issue link that was created
	reply := &model.Post{
		Message:   msg,
		ChannelId: post.ChannelId,
		RootId:    rootID,
		UserId:    in.mattermostUserID.String(),
	}
	err = p.client.Post.CreatePost(reply)
	if err != nil {
		return nil, http.StatusInternalServerError, errors.WithMessage(err, "failed to create notification post "+in.PostID)
	}

	return added, http.StatusOK, nil
}

var errCommentPermission = errors.New("you do not have permission to create a comment in the selected Jira issue. Please choose another issue or contact your Jira admin")

func isCommentPermissionError(err error) bool {
	return strings.Contains(err.Error(), "you do not have the permission to comment on this issue")
}

func notifyOnFailedAttachment(instance Instance, mattermostUserID, issueKey string, err error, format string, args ...interface{}) {
	msg := "Failed to attach to issue: " + issueKey + ", " + fmt.Sprintf(format, args...)

	instance.Common().Plugin.client.Log.Error(fmt.Sprintf("%s: %v", msg, err), "issue", issueKey)
	errMsg := err.Error()
	if len(errMsg) > 2048 {
		errMsg = errMsg[:2048]
	}
	_, _ = instance.Common().Plugin.CreateBotDMtoMMUserID(mattermostUserID,
		"%s. Please notify your system administrator.\n%s", msg, errMsg)
}

func getPermaLink(instance Instance, postID string, currentTeam string) string {
	return fmt.Sprintf("%v/%v/pl/%v", instance.Common().Plugin.GetSiteURL(), currentTeam, postID)
}

func getIssueCustomFieldValue(issue *jira.Issue, key string) StringSet {
	m, exists := issue.Fields.Unknowns.Value(key)
	if !exists || m == nil {
		return nil
	}

	switch value := m.(type) {
	case string:
		return NewStringSet(value)
	case []string:
		return NewStringSet(value...)
	case []interface{}:
		// multi-select value
		// Checkboxes, multi-select dropdown
		result := NewStringSet()
		for _, v := range value {
			s, ok := v.(string)
			if ok {
				result = result.Add(s)
				continue
			}

			obj, ok := v.(map[string]interface{})
			if !ok {
				return nil
			}
			id, ok := obj["id"].(string)
			if !ok {
				return nil
			}
			result = result.Add(id)
		}
		return result
	case map[string]interface{}:
		// single-select value
		// Radio buttons, single-select dropdown
		id, ok := value["id"].(string)
		if !ok {
			return nil
		}
		return NewStringSet(id)
	}

	return nil
}

func getIssueFieldValue(issue *jira.Issue, key string) StringSet {
	if issue == nil || issue.Fields == nil {
		return NewStringSet()
	}

	key = strings.ToLower(key)

	switch key {
	case statusField:
		if issue.Fields.Status != nil {
			return NewStringSet(issue.Fields.Status.ID)
		}
	case labelsField:
		return NewStringSet(issue.Fields.Labels...)
	case priorityField:
		if issue.Fields.Priority != nil {
			return NewStringSet(issue.Fields.Priority.ID)
		}
	case reporterField:
		if issue.Fields.Reporter != nil {
			return NewStringSet(issue.Fields.Reporter.AccountID)
		}
	case assigneeField:
		if issue.Fields.Assignee != nil {
			return NewStringSet(issue.Fields.Assignee.AccountID)
		}
	case "fixversions":
		result := NewStringSet()
		if issue.Fields.FixVersions != nil {
			for _, v := range issue.Fields.FixVersions {
				if v != nil {
					result = result.Add(v.ID)
				}
			}
		}
		return result
	case "versions":
		result := NewStringSet()
		if issue.Fields.AffectsVersions != nil {
			for _, v := range issue.Fields.AffectsVersions {
				if v != nil {
					result = result.Add(v.ID)
				}
			}
		}
		return result
	case "components":
		result := NewStringSet()
		if issue.Fields.Components != nil {
			for _, v := range issue.Fields.Components {
				if v != nil {
					result = result.Add(v.ID)
				}
			}
		}
		return result
	default:
		value := getIssueCustomFieldValue(issue, key)
		if value != nil {
			return value
		}
	}

	return NewStringSet()
}

func (p *Plugin) getIssueAsSlackAttachment(instance Instance, connection *Connection, issueKey string, showActions bool) ([]*model.MessageAttachment, error) {
	client, err := instance.GetClient(connection)
	if err != nil {
		return nil, err
	}

	issue, err := client.GetIssue(issueKey, nil)
	if err != nil {
		switch StatusCode(err) {
		case http.StatusNotFound:
			return nil, errors.New("we couldn't find the issue key, or you do not have the appropriate permissions to view the issue. Please try again or contact your Jira administrator")

		case http.StatusUnauthorized, http.StatusForbidden:
			return nil, errors.New("you do not have the appropriate permissions to view the issue. Please contact your Jira administrator")

		default:
			return nil, errors.WithMessage(err, "request to Jira failed")
		}
	}

	return asSlackAttachment(instance, client, issue, showActions)
}

func (p *Plugin) UnassignIssue(instance Instance, mattermostUserID types.ID, issueKey string) (string, error) {
	connection, err := p.userStore.LoadConnection(instance.GetID(), mattermostUserID)
	if err != nil {
		return "", err
	}
	client, err := instance.GetClient(connection)
	if err != nil {
		return "", err
	}

	// check for valid issue key
	_, err = client.GetIssue(issueKey, nil)
	if err != nil {
		return "", errors.Errorf("We couldn't find the issue key `%s`. Please confirm the issue key and try again.", issueKey)
	}

	if err := client.UpdateAssignee(issueKey, &jira.User{}); err != nil {
		if StatusCode(err) == http.StatusForbidden {
			return "", errors.New("You do not have the appropriate permissions to perform this action. Please contact your Jira administrator.")
		}
		return "", err
	}

	permalink := fmt.Sprintf("%v/browse/%v", instance.GetJiraBaseURL(), issueKey)

	msg := fmt.Sprintf("Unassigned Jira issue [%s](%s)", issueKey, permalink)
	return msg, nil
}

const MinUserSearchQueryLength = 3

func (p *Plugin) AssignIssue(instance Instance, mattermostUserID types.ID, issueKey, userSearch string, assignee *jira.User) (string, error) {
	connection, err := p.userStore.LoadConnection(instance.GetID(), mattermostUserID)
	if err != nil {
		return "", err
	}
	client, err := instance.GetClient(connection)
	if err != nil {
		return "", err
	}

	// required minimum of three letters in assignee value
	if len(userSearch) < MinUserSearchQueryLength {
		errorMsg := fmt.Sprintf("`%s` contains less than %v characters.", userSearch, MinUserSearchQueryLength)
		return errorMsg, nil
	}

	user, err := assignIssueWithClient(client, issueKey, userSearch, assignee)
	var notice assignNotice
	if errors.As(err, &notice) {
		return notice.Error(), nil
	}
	if err != nil {
		return "", err
	}

	permalink := fmt.Sprintf("%v/browse/%v", instance.GetJiraBaseURL(), issueKey)

	msg := fmt.Sprintf("`%s` assigned to Jira issue [%s](%s)", user.DisplayName, issueKey, permalink)
	return msg, nil
}

// assignNotice is an assign failure that the slash command replies with instead of reporting an error.
type assignNotice struct {
	RESTError
}

// assignIssueWithClient assigns the issue to assignee, or to the one assignable user matching userSearch
// when assignee is nil.
func assignIssueWithClient(client Client, issueKey, userSearch string, assignee *jira.User) (*jira.User, error) {
	// check for valid issue key
	_, err := client.GetIssue(issueKey, nil)
	if err != nil {
		errorMsg := fmt.Sprintf("We couldn't find the issue key `%s`.  Please confirm the issue key and try again.", issueKey)
		return nil, assignNotice{RESTError{errors.New(errorMsg), http.StatusNotFound}}
	}

	// Get list of assignable users
	jiraUsers := []jira.User{}
	if assignee != nil {
		jiraUsers = append(jiraUsers, *assignee)
	} else {
		jiraUsers, err = client.SearchUsersAssignableToIssue(issueKey, userSearch, 10)
		if StatusCode(err) == http.StatusUnauthorized {
			return nil, assignNotice{RESTError{errors.New("You do not have the appropriate permissions to perform this action. Please contact your Jira administrator."), http.StatusForbidden}}
		}
		if err != nil {
			return nil, err
		}
	}

	// handle number of returned jira users
	if len(jiraUsers) == 0 {
		return nil, RESTError{fmt.Errorf("we couldn't find the assignee. Please use a Jira member and try again"), http.StatusNotFound}
	}

	if len(jiraUsers) > 1 {
		errorMsg := fmt.Sprintf("`%s` matches %d or more users.  Please specify a unique assignee.\n", userSearch, len(jiraUsers))
		for i := range jiraUsers {
			name := jiraUsers[i].DisplayName
			extra := jiraUsers[i].Name
			if jiraUsers[i].EmailAddress != "" {
				if extra != "" {
					extra += ", "
				}
				extra += jiraUsers[i].EmailAddress
			}
			if extra != "" {
				name += " (" + extra + ")"
			}
			errorMsg += fmt.Sprintf("* %+v\n", name)
		}
		return nil, RESTError{errors.New(errorMsg), http.StatusBadRequest}
	}

	// user is array of one object
	user := jiraUsers[0]

	// From Jira error: query parameters 'accountId' and 'username' are mutually exclusive.
	// Here, we must choose one and one only and nil the other user field.
	// Choosing user.AccountID over user.Name, but check if AccountId is empty.
	// For server instances, AccountID is empty
	if user.AccountID != "" {
		user.Name = ""
	}

	if err := client.UpdateAssignee(issueKey, &user); err != nil {
		return nil, err
	}
	return &user, nil
}

type InTransitionIssue struct {
	mattermostUserID types.ID
	InstanceID       types.ID `json:"instance_id"`
	PostToChannelID  string   `json:"channel_id"`
	IssueKey         string   `json:"issue_key"`
	ToState          string   `json:"to_state"`
}

func (p *Plugin) TransitionIssue(in *InTransitionIssue) (string, error) {
	client, instance, _, err := p.getClient(in.InstanceID, in.mattermostUserID)
	if err != nil {
		return "", err
	}

	transition, err := transitionIssueWithClient(client, in.IssueKey, in.ToState)
	if err != nil {
		return "", err
	}

	msg := fmt.Sprintf("[%s](%v/browse/%v) transitioned to `%s`",
		in.IssueKey, instance.GetJiraBaseURL(), in.IssueKey, transition.To.Name)

	issue, err := client.GetIssue(in.IssueKey, nil)
	if err != nil {
		switch StatusCode(err) {
		case http.StatusNotFound:
			return "", errors.New("we couldn't find the issue key, or you do not have the appropriate permissions to view the issue. Please try again or contact your Jira administrator")

		case http.StatusUnauthorized:
			return "", errors.New("you do not have the appropriate permissions to view the issue. Please contact your Jira administrator")

		default:
			return "", errors.WithMessage(err, "request to Jira failed")
		}
	}

	attachments, err := asSlackAttachment(instance, client, issue, true)
	if err != nil {
		return "", err
	}

	post := makePost(p.getUserID(), in.PostToChannelID, msg)
	post.AddProp("attachments", attachments)
	p.client.Post.SendEphemeralPost(in.mattermostUserID.String(), post)

	return msg, nil
}

// transitionIssueWithClient runs the one transition whose target status matches toState,
// ignoring case and spaces.
func transitionIssueWithClient(client Client, issueKey, toState string) (*jira.Transition, error) {
	transitions, err := client.GetTransitions(issueKey)
	if err != nil {
		return nil, RESTError{errors.New("we couldn't find the issue key. Please confirm the issue key and try again. You may not have permissions to access this issue"), http.StatusNotFound}
	}
	if len(transitions) < 1 {
		return nil, RESTError{errors.New("you do not have the appropriate permissions to perform this action. Please contact your Jira administrator"), http.StatusForbidden}
	}

	var transition jira.Transition
	matchingStates := []string{}
	availableStates := []string{}

	potentialState := strings.ToLower(strings.Join(strings.Fields(toState), ""))
	for _, t := range transitions {
		validState := strings.ToLower(strings.Join(strings.Fields(t.To.Name), ""))
		if strings.Contains(validState, potentialState) {
			matchingStates = append(matchingStates, t.To.Name)
			transition = t
		}
		availableStates = append(availableStates, t.To.Name)
	}

	switch len(matchingStates) {
	case 0:
		return nil, RESTError{errors.Errorf("%q is not a valid state. Please use one of: %q",
			toState, strings.Join(availableStates, ", ")), http.StatusBadRequest}

	case 1:
		// proceed

	default:
		return nil, RESTError{errors.Errorf("please be more specific, %q matched several states: %q",
			toState, strings.Join(matchingStates, ", ")), http.StatusBadRequest}
	}

	if err := client.DoTransition(issueKey, transition.ID); err != nil {
		return nil, err
	}
	return &transition, nil
}

func (p *Plugin) getClient(instanceID, mattermostUserID types.ID) (Client, Instance, *Connection, error) {
	instance, err := p.instanceStore.LoadInstance(instanceID)
	if err != nil {
		return nil, nil, nil, err
	}
	connection, err := p.userStore.LoadConnection(instance.GetID(), mattermostUserID)
	if err != nil {
		return nil, nil, nil, err
	}
	client, err := instance.GetClient(connection)
	if err != nil {
		return nil, nil, nil, err
	}
	return client, instance, connection, nil
}

func (p *Plugin) httpGetIssueByKey(w http.ResponseWriter, r *http.Request) (int, error) {
	if r.Method != http.MethodGet {
		return respondErr(w, http.StatusMethodNotAllowed, fmt.Errorf("request: %s is not allowed, must be GET", r.Method))
	}

	mattermostUserID := r.Header.Get(HeaderMattermostUserID)
	if mattermostUserID == "" {
		return respondErr(w, http.StatusUnauthorized, errors.New("not authorized"))
	}

	instanceID := r.FormValue(ParamInstanceID)
	issueKey := r.FormValue(ParamIssueKey)
	issue, err := p.GetIssueByKey(types.ID(instanceID), types.ID(mattermostUserID), issueKey)
	if err != nil {
		return respondErr(w, StatusCode(err), err)
	}

	return respondJSON(w, issue)
}

func (p *Plugin) GetIssueByKey(instanceID, mattermostUserID types.ID, issueKey string) (*jira.Issue, error) {
	client, _, _, err := p.getClient(instanceID, mattermostUserID)
	if err != nil {
		return nil, err
	}

	issue, err := client.GetIssue(issueKey, nil)
	if err != nil {
		return nil, issueLookupError(err)
	}
	issue.Fields.Description = preProcessText(issue.Fields.Description)
	return issue, nil
}

// issueLookupError turns a failed issue fetch into an error with a status the user can act on.
func issueLookupError(err error) error {
	switch StatusCode(err) {
	case http.StatusNotFound:
		return RESTError{
			errors.New("we couldn't find the issue key, or you do not have the appropriate permissions to view the issue. Please try again or contact your Jira administrator"),
			http.StatusNotFound,
		}

	case http.StatusUnauthorized, http.StatusForbidden:
		return RESTError{
			errors.New("you do not have the appropriate permissions to view the issue. Please contact your Jira administrator"),
			http.StatusForbidden,
		}

	default:
		return errors.WithMessage(err, "request to Jira failed")
	}
}

func (p *Plugin) GetIssueDataWithAPIToken(issueID string, instance Instance) (*jira.Issue, error) {
	client := p.instanceHTTPClient(instance, 0)
	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/rest/api/2/issue/%s", instance.GetJiraBaseURL(), issueID), nil)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to create http request for fetching issue data. IssueID: %s", issueID)
	}

	resp, err := p.doAdminAPITokenRequest(client, req, instance)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to get issue data. IssueID: %s", issueID)
	}

	if resp == nil || resp.Body == nil {
		return nil, errors.Wrapf(err, "missing data for issue. StatusCode: %d, IssueID: %s", resp.StatusCode, issueID)
	}

	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to read issue data. StatusCode: %d, IssueID: %s", resp.StatusCode, issueID)
	}

	if resp.StatusCode == http.StatusNotFound {
		return nil, errors.Errorf("issue does not exist or user does not have permission to fetch the issue details. StatusCode: %d, IssueID: %s", resp.StatusCode, issueID)
	} else if resp.StatusCode == http.StatusForbidden {
		return nil, errors.Errorf("user does not have permission to fetch the issue details. StatusCode: %d, IssueID: %s", resp.StatusCode, issueID)
	}

	issue := &jira.Issue{}
	if err = json.Unmarshal(body, issue); err != nil {
		return nil, errors.Wrapf(err, "failed to unmarshal issue data. IssueID: %s", issueID)
	}

	return issue, nil
}

// GetWatchersWithAPIToken fetches the watcher list for an issue using the
// admin API token configured in plugin settings. This serves as a fallback
// when none of the issue's Creator, Assignee, or Reporter have connected
// Jira accounts, or when their token is rejected. Works with both Jira Cloud (email + API token via HTTP
// Basic auth) and Server/Data Center (PAT via HTTP Bearer auth).
func (p *Plugin) GetWatchersWithAPIToken(issueKeyOrID string, instance Instance) (*jira.Watches, error) {
	isCloud := instance.Common().IsCloudInstance()
	apiVersion := "2"
	if isCloud {
		apiVersion = "3"
	}

	httpClient := p.instanceHTTPClient(instance, 30*time.Second)
	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/rest/api/%s/issue/%s/watchers", instance.GetJiraBaseURL(), apiVersion, issueKeyOrID), nil)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to create HTTP request for fetching watchers. Issue: %s", issueKeyOrID)
	}

	resp, err := p.doAdminAPITokenRequest(httpClient, req, instance)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to fetch watchers. Issue: %s", issueKeyOrID)
	}
	if resp == nil || resp.Body == nil {
		return nil, errors.Errorf("missing response data for watchers. Issue: %s", issueKeyOrID)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to read watchers response. StatusCode: %d, Issue: %s", resp.StatusCode, issueKeyOrID)
	}

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, errors.Errorf("issue does not exist or admin does not have permission to view watchers. StatusCode: %d, Issue: %s", resp.StatusCode, issueKeyOrID)
	case http.StatusUnauthorized, http.StatusForbidden:
		// Log the auth rejection reason (never the token) to help diagnose cases like
		// expired/invalid credentials, CAPTCHA challenges, or missing project permissions.
		p.client.Log.Debug("Admin API token request for watchers was rejected",
			"statusCode", resp.StatusCode,
			"seraphLoginReason", resp.Header.Get("X-Seraph-LoginReason"),
			"isCloud", isCloud,
			"issue", issueKeyOrID)
		return nil, errors.Errorf("admin does not have permission to view watchers. StatusCode: %d, Issue: %s", resp.StatusCode, issueKeyOrID)
	default:
		return nil, errors.Errorf("unexpected status code when fetching watchers. StatusCode: %d, Issue: %s", resp.StatusCode, issueKeyOrID)
	}

	var watchers jira.Watches
	if err = json.Unmarshal(body, &watchers); err != nil {
		return nil, errors.Wrapf(err, "failed to unmarshal watchers data. Issue: %s", issueKeyOrID)
	}

	return &watchers, nil
}

func (p *Plugin) checkIssueWatchers(wh *webhook, instanceID types.ID) {
	if !wh.eventTypes.ContainsAny(createdCommentEvent) {
		return
	}

	jwhook := wh.JiraWebhook
	commentAuthor := mdUser(&jwhook.Comment.UpdateAuthor)
	quoted := quoteIssueComment(preProcessText(jwhook.Comment.Body))
	var commentMessage string
	if quoted != "" {
		commentMessage = fmt.Sprintf("%s **commented** on %s:\n%s\n\n*You are watching this %s*",
			commentAuthor, jwhook.mdKeySummaryLink(), quoted, jwhook.mdIssueType())
	} else {
		commentMessage = fmt.Sprintf("%s **commented** on %s\n\n*You are watching this %s*",
			commentAuthor, jwhook.mdKeySummaryLink(), jwhook.mdIssueType())
	}

	var watchers *jira.Watches
	lookupSource := "connected_user"
	client, connection, err := wh.fetchConnectedUser(p, instanceID)
	if err != nil {
		p.errorf("error while fetching connected users for the instanceID %v, Error: %v", instanceID, err)
		return
	}
	if client == nil {
		p.client.Log.Info("No connected users found for watcher lookup, falling back to admin API token",
			"instanceID", instanceID.String(), "issue_id", wh.Issue.ID)
	} else {
		watchers, err = client.GetWatchers(instanceID.String(), wh.Issue.ID, connection)
		if err != nil {
			p.client.Log.Warn("Watcher lookup with connected user's token failed, falling back to admin API token",
				"instanceID", instanceID.String(), "issue_id", wh.Issue.ID, "mattermost_user_id", connection.MattermostUserID.String(),
				"status_code", StatusCode(err), "error", err.Error())
		}
	}
	if watchers == nil {
		lookupSource = "admin_api_token"
		watchers, err = p.getWatchersWithAdminAPIToken(wh, instanceID)
		if err != nil {
			p.errorf("error while getting watchers for the issue id %v, err: %v", wh.Issue.ID, err)
			return
		}
	}

	if watchers.WatchCount > 0 && len(watchers.Watchers) == 0 {
		p.client.Log.Warn("Jira returned a non-zero watch count but an empty watcher list; "+
			"the Jira account used for watcher lookup likely lacks the 'View voters and watchers' project permission",
			"issue_id", wh.Issue.ID, "watch_count", watchers.WatchCount, "instance_id", instanceID.String(), "lookup_source", lookupSource)
		return
	}

	authorVal := jwhook.Comment.UpdateAuthor
	var author *jira.User
	if authorVal.AccountID != "" || authorVal.Name != "" {
		author = &authorVal
	}
	for idx, watcherUser := range watchers.Watchers {
		if watcherUser == nil {
			p.client.Log.Warn("nil watcherUser in watchers.Watchers", "issue_id", wh.Issue.ID, "index", idx)
			continue
		}
		if watcherUser.AccountID == "" && watcherUser.Name == "" {
			p.client.Log.Warn("Skipping watcher with empty accountId and name; cannot map to a Mattermost user",
				"issue_id", wh.Issue.ID, "index", idx, "lookup_source", lookupSource,
				"display_name", watcherUser.DisplayName)
			continue
		}
		if !shouldNotifyWatcherUser(*watcherUser, author) {
			continue
		}

		whUserNotification := webhookUserNotification{
			jiraUsername:     watcherUser.Name,
			jiraAccountID:    watcherUser.AccountID,
			message:          commentMessage,
			postType:         PostTypeComment,
			commentSelf:      wh.JiraWebhook.Comment.Self,
			notificationType: notificationTypeWatching,
		}

		wh.notifications = append(wh.notifications, whUserNotification)
	}
}

func (p *Plugin) getWatchersWithAdminAPIToken(wh *webhook, instanceID types.ID) (*jira.Watches, error) {
	instance, err := p.instanceStore.LoadInstance(instanceID)
	if err != nil {
		return nil, errors.Wrap(err, "failed to load instance for admin API token watcher lookup")
	}
	if !p.hasAdminAPIToken(instance) {
		return nil, errors.New("no usable connected user token and no admin API token configured")
	}

	issueRef := wh.Issue.ID
	if wh.Issue.Key != "" {
		issueRef = wh.Issue.Key
	}
	return p.GetWatchersWithAPIToken(issueRef, instance)
}

func (p *Plugin) applyReporterNotification(wh *webhook, instanceID types.ID, reporter *jira.User) {
	if !wh.eventTypes.ContainsAny(createdCommentEvent) {
		return
	}

	jwhook := wh.JiraWebhook
	if reporter == nil ||
		(reporter.Name != "" && reporter.Name == jwhook.User.Name) ||
		(reporter.AccountID != "" && reporter.AccountID == jwhook.Comment.UpdateAuthor.AccountID) {
		return
	}

	commentAuthor := mdUser(&jwhook.Comment.UpdateAuthor)
	quoted := quoteIssueComment(preProcessText(jwhook.Comment.Body))
	var commentMessage string
	if quoted != "" {
		commentMessage = fmt.Sprintf("%s **commented** on %s:\n%s\n\n*You reported this %s*",
			commentAuthor, jwhook.mdKeySummaryLink(), quoted, jwhook.mdIssueType())
	} else {
		commentMessage = fmt.Sprintf("%s **commented** on %s\n\n*You reported this %s*",
			commentAuthor, jwhook.mdKeySummaryLink(), jwhook.mdIssueType())
	}

	connection, err := p.GetUserSetting(wh, instanceID, reporter.Name, reporter.AccountID)
	if err != nil || connection.Settings == nil || !connection.Settings.ShouldReceiveNotification(notificationTypeReporter) {
		return
	}

	wh.notifications = append(wh.notifications, webhookUserNotification{
		jiraUsername:     reporter.Name,
		jiraAccountID:    reporter.AccountID,
		message:          commentMessage,
		postType:         PostTypeComment,
		commentSelf:      jwhook.Comment.Self,
		notificationType: notificationTypeReporter,
	})
}

func (p *Plugin) GetUserSetting(wh *webhook, instanceID types.ID, jiraAccountID, jiraUsername string) (*Connection, error) {
	instance, err := p.instanceStore.LoadInstance(instanceID)
	if err != nil {
		return nil, err
	}

	var mattermostUserID types.ID
	jiraUserID := jiraAccountID
	if jiraUserID == "" {
		jiraUserID = jiraUsername
	}

	mattermostUserID, err = p.userStore.LoadMattermostUserID(instance.GetID(), jiraUserID)
	if err != nil {
		return nil, err
	}

	connection, err := p.userStore.LoadConnection(instanceID, mattermostUserID)
	if err != nil {
		return nil, err
	}

	return connection, nil
}

func (s *ConnectionSettings) ShouldReceiveNotification(role string) bool {
	if val, ok := s.RolesForDMNotification[role]; ok {
		return val
	}

	// Check old setting for backwards compatibility
	return s.Notifications
}

func (p *Plugin) fetchConnectedUserFromAccount(account map[string]string, instance Instance) (Client, *Connection, error) {
	accountKey := account[jiraUserName]
	if account[jiraUserAccountID] != "" {
		accountKey = account[jiraUserAccountID]
	}
	mattermostUserID, err := p.userStore.LoadMattermostUserID(instance.GetID(), accountKey)
	if err != nil {
		return nil, nil, err
	}

	connection, err := p.userStore.LoadConnection(instance.GetID(), mattermostUserID)
	if err != nil {
		return nil, nil, err
	}

	client, err := instance.GetClient(connection)
	if err != nil {
		return nil, connection, err
	}

	return client, connection, nil
}

func appendAccountInformation(accountID, name string, accountInformation *[]map[string]string) {
	*accountInformation = append(*accountInformation, map[string]string{
		jiraUserAccountID: accountID,
		jiraUserName:      name,
	})
}

func (wh *webhook) fetchConnectedUser(p *Plugin, instanceID types.ID) (Client, *Connection, error) {
	var accountInformation []map[string]string

	if wh.Issue.Fields != nil {
		if wh.Issue.Fields.Creator != nil {
			appendAccountInformation(wh.Issue.Fields.Creator.AccountID, wh.Issue.Fields.Creator.Name, &accountInformation)
		}
		if wh.Issue.Fields.Assignee != nil {
			appendAccountInformation(wh.Issue.Fields.Assignee.AccountID, wh.Issue.Fields.Assignee.Name, &accountInformation)
		}
		if wh.Issue.Fields.Reporter != nil {
			appendAccountInformation(wh.Issue.Fields.Reporter.AccountID, wh.Issue.Fields.Reporter.Name, &accountInformation)
		}
	}

	instance, err := p.instanceStore.LoadInstance(instanceID)
	if err != nil {
		return nil, nil, err
	}
	for _, account := range accountInformation {
		client, connection, err := p.fetchConnectedUserFromAccount(account, instance)
		if err != nil {
			continue
		}

		return client, connection, nil
	}

	return nil, nil, nil
}

type ProjectSearchResponse struct {
	Self       string           `json:"self"`
	MaxResults int              `json:"maxResults"`
	StartAt    int              `json:"startAt"`
	Total      int              `json:"total"`
	IsLast     bool             `json:"isLast"`
	Values     jira.ProjectList `json:"values"`
}

func (p *Plugin) GetProjectListWithAPIToken(instance Instance) (*jira.ProjectList, error) {
	instanceID := instance.GetID().String()
	client := p.instanceHTTPClient(instance, 0)
	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/rest/api/3/project/search", instance.GetJiraBaseURL()), nil)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to create HTTP request for fetching project list data. InstanceID: %s", instanceID)
	}

	resp, err := p.doAdminAPITokenRequest(client, req, instance)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to fetch project list data. InstanceID: %s", instanceID)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, errors.Errorf("unexpected status code: %d. InstanceID: %s", resp.StatusCode, instanceID)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, errors.Wrap(err, "failed to read response body")
	}

	var projectResponse ProjectSearchResponse
	if err = json.Unmarshal(body, &projectResponse); err != nil {
		return nil, errors.Wrap(err, "failed to unmarshal project list response")
	}

	return &projectResponse.Values, nil
}

func shouldNotifyWatcherUser(watcher jira.Watcher, author *jira.User) bool {
	if author == nil {
		return true
	}

	if watcher.AccountID != "" && author.AccountID != "" {
		return watcher.AccountID != author.AccountID
	}

	if watcher.Name != "" && author.Name != "" {
		return watcher.Name != author.Name
	}

	return true
}
