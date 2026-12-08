// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	jira "github.com/andygrunwald/go-jira"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/pkg/errors"
	"golang.org/x/oauth2"

	"github.com/mattermost/mattermost-plugin-jira/server/utils"
	"github.com/mattermost/mattermost-plugin-jira/server/utils/kvstore"
	"github.com/mattermost/mattermost-plugin-jira/server/utils/types"
)

type cloudOAuthInstance struct {
	*InstanceCommon

	// The SiteURL may change as we go, so we store the PluginKey when it was installed
	MattermostKey string

	JiraResourceID   string
	JiraClientID     string
	JiraClientSecret string
	JiraBaseURL      string
	CodeVerifier     string
	CodeChallenge    string
	JWTInstance      *cloudInstance
}

type CloudOAuthConfigure struct {
	InstanceURL  string `json:"instance_url"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

type JiraAccessibleResources []struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

type PKCEParams struct {
	CodeVerifier  string
	CodeChallenge string
}

var _ Instance = (*cloudOAuthInstance)(nil)

const (
	defaultAtlassianAuthBaseURL = "https://auth.atlassian.com"
	defaultAtlassianAPIBaseURL  = "https://api.atlassian.com"
)

// Only E2E builds override these (via -ldflags -X) to point at a fake Atlassian; -X requires constant initializers.
var (
	atlassianAuthBaseURL = defaultAtlassianAuthBaseURL
	atlassianAPIBaseURL  = defaultAtlassianAPIBaseURL
)

var jiraOAuthAccessibleResourcesURL = atlassianAPIBaseURL + "/oauth/token/accessible-resources"

func atlassianURLsOverridden() bool {
	return atlassianAuthBaseURL != defaultAtlassianAuthBaseURL || atlassianAPIBaseURL != defaultAtlassianAPIBaseURL
}

const (
	JiraScopes          = "read:jira-user,read:jira-work,write:jira-work,read:board-scope:jira-software,read:project:jira,read:sprint:jira-software"
	JiraScopesOffline   = JiraScopes + ",offline_access"
	JiraResponseType    = "code"
	JiraConsent         = "consent"
	PKCEByteArrayLength = 32
)

func (p *Plugin) installCloudOAuthInstance(rawURL string) (string, *cloudOAuthInstance, error) {
	jiraURL, err := utils.NormalizeJiraURL(rawURL)
	if err != nil {
		return "", nil, err
	}
	if !utils.IsJiraCloudURL(jiraURL) {
		return "", nil, errors.Errorf("`%s` is a Jira server URL instead of a Jira Cloud URL", jiraURL)
	}
	jiraURL, err = p.checkJiraURL(jiraURL)
	if err != nil {
		return "", nil, err
	}

	params, err := getS256PKCEParams()
	if err != nil {
		return "", nil, err
	}

	newInstance := &cloudOAuthInstance{
		InstanceCommon: newInstanceCommon(p, CloudOAuthInstanceType, types.ID(jiraURL)),
		MattermostKey:  p.GetPluginKey(),
		JiraBaseURL:    jiraURL,
		CodeVerifier:   params.CodeVerifier,
		CodeChallenge:  params.CodeChallenge,
	}

	existingInstance, err := p.instanceStore.LoadInstance(types.ID(jiraURL))
	if err != nil && !errors.Is(err, kvstore.ErrNotFound) {
		return "", nil, errors.Wrapf(err, "failed to load existing jira instance. ID: %s", jiraURL)
	}

	// Handle backwards compatibility with existing JWT instance
	if existingInstance != nil {
		if existingInstance.Common().Type == CloudOAuthInstanceType {
			oauthInstance, ok := existingInstance.(*cloudOAuthInstance)
			if !ok {
				return "", nil, errors.Wrapf(err, "failed to assert existing cloud-oauth instance as cloudOAuthInstance. ID: %s", jiraURL)
			}

			newInstance.JWTInstance = oauthInstance.JWTInstance
			if newInstance.JWTInstance != nil {
				p.API.LogDebug("Installing cloud-oauth over existing cloud-oauth instance. Carrying over existing saved JWT instance.")
			} else {
				p.API.LogDebug("Installing cloud-oauth over existing cloud-oauth instance. There exists no previous JWT instance to carry over.")
			}
		} else if existingInstance.Common().Type == CloudInstanceType {
			jwtInstance, ok := existingInstance.(*cloudInstance)
			if !ok {
				return "", nil, errors.Wrapf(err, "failed to assert existing cloud instance as cloudInstance. ID: %s", jiraURL)
			}

			newInstance.JWTInstance = jwtInstance
			p.API.LogDebug("Installing cloud-oauth over existing cloud JWT instance. Carrying over existing saved JWT instance.")
		}
	} else {
		p.API.LogDebug("Installing new cloud-oauth instance. There exists no previous JWT instance to carry over.")
	}

	if err = p.InstallInstance(newInstance); err != nil {
		return "", nil, errors.Wrapf(err, "failed to install cloud-oauth instance. ID: %s", jiraURL)
	}

	return jiraURL, newInstance, nil
}

func (ci *cloudOAuthInstance) GetClient(connection *Connection) (Client, error) {
	client, _, err := ci.getClientForConnection(connection)
	if err != nil {
		return nil, errors.WithMessage(err, fmt.Sprintf("failed to get Jira client for the user %s", connection.DisplayName))
	}
	return newCloudClient(client), nil
}

func (ci *cloudOAuthInstance) getClientForConnection(connection *Connection) (*jira.Client, *http.Client, error) {
	oauth2Conf := ci.GetOAuthConfig()
	ctx := context.Background()

	// Checking if this user's connection is for a JWT instance
	if connection.OAuth2Token == nil {
		if ci.JWTInstance != nil {
			ci.Plugin.API.LogDebug("Returning a JWT token client since the stored JWT instance is not nil and the user's oauth token is nil")
			return ci.JWTInstance.getClientForConnection(connection)
		}

		return nil, nil, errors.New("failed to create client for OAuth instance: no JWT instance found, and connection's OAuth token is missing")
	}

	tokenSource := oauth2Conf.TokenSource(ctx, connection.OAuth2Token)
	client := oauth2.NewClient(ctx, tokenSource)

	// Get a new token, if Access Token has expired
	currentToken := connection.OAuth2Token
	updatedToken, err := tokenSource.Token()
	if err != nil {
		// Disconnect the user and notify them to reconnect their account
		if strings.Contains(err.Error(), "invalid_grant") {
			ci.Plugin.disconnectUserDueToExpiredToken(connection.MattermostUserID, ci.GetID())
			return nil, nil, errors.Wrap(err, "your Jira token has expired, please use `/jira connect` to reconnect your account")
		}
		return nil, nil, errors.Wrap(err, "failed to get a new refreshed token for the user")
	}

	if updatedToken.RefreshToken != currentToken.RefreshToken {
		connection.OAuth2Token = updatedToken

		// Store this new access token & refresh token to get a new access token in future when it has expired
		if err = ci.Plugin.userStore.StoreConnection(ci.Common().InstanceID, connection.MattermostUserID, connection); err != nil {
			return nil, nil, err
		}
	}

	resourceID, err := ci.resolveJiraCloudResourceID(*client)
	if err != nil {
		if errors.Is(err, errTokenExpired) {
			ci.Plugin.disconnectUserDueToExpiredToken(connection.MattermostUserID, ci.GetID())
			return nil, nil, errors.New("your Jira token has expired, please use `/jira connect` to reconnect your account")
		}
		return nil, nil, err
	}

	if ci.JiraResourceID != resourceID {
		ci.JiraResourceID = resourceID
		// Cached so the lookup above stops running on every Jira request. A
		// failure only costs the next request another lookup.
		if err := ci.Plugin.instanceStore.StoreInstance(ci); err != nil {
			ci.Plugin.client.Log.Warn("Failed to cache the resolved Jira resource ID",
				"instance_id", string(ci.InstanceID), "error", err.Error())
		}
	}

	jiraClient, err := jira.NewClient(client, ci.GetURL())
	return jiraClient, client, err
}

func (ci *cloudOAuthInstance) GetDisplayDetails() map[string]string {
	return map[string]string{
		"Jira Cloud Mattermost Key": ci.MattermostKey,
	}
}

func (ci *cloudOAuthInstance) GetUserConnectURL(mattermostUserID string) (string, *http.Cookie, error) {
	oauthConf := ci.GetOAuthConfig()
	state := fmt.Sprintf("%s_%s", model.NewId()[0:15], mattermostUserID)
	url := oauthConf.AuthCodeURL(
		state,
		oauth2.SetAuthURLParam("audience", "api.atlassian.com"),
		oauth2.SetAuthURLParam("state", state),
		oauth2.SetAuthURLParam("response_type", "code"),
		oauth2.SetAuthURLParam("prompt", "consent"),
		oauth2.SetAuthURLParam("code_challenge_method", "S256"),
		oauth2.SetAuthURLParam("code_challenge", ci.CodeChallenge),
	)
	if err := ci.Plugin.otsStore.StoreOneTimeSecret(mattermostUserID, state); err != nil {
		return "", nil, err
	}
	return url, nil, nil
}

func (ci *cloudOAuthInstance) GetOAuthConfig() *oauth2.Config {
	return &oauth2.Config{
		ClientID:     ci.JiraClientID,
		ClientSecret: ci.JiraClientSecret,
		Scopes:       strings.Split(JiraScopesOffline, ","),
		RedirectURL:  fmt.Sprintf("%s%s", ci.Plugin.GetPluginURL(), instancePath(routeOAuth2Complete, ci.InstanceID)),
		Endpoint: oauth2.Endpoint{
			AuthURL:  atlassianAuthBaseURL + "/authorize",
			TokenURL: atlassianAuthBaseURL + "/oauth/token",
		},
	}
}

func (ci *cloudOAuthInstance) GetURL() string {
	return atlassianAPIBaseURL + "/ex/jira/" + ci.JiraResourceID
}

func (ci *cloudOAuthInstance) GetJiraBaseURL() string {
	return normalizeJiraBaseURL(ci.JiraBaseURL)
}

func (ci *cloudOAuthInstance) GetManageAppsURL() string {
	return fmt.Sprintf("%s/plugins/servlet/applinks/listApplicationLinks", ci.GetJiraBaseURL())
}

func (ci *cloudOAuthInstance) GetManageWebhooksURL() string {
	return fmt.Sprintf("%s/plugins/servlet/webhooks", ci.GetJiraBaseURL())
}

func (ci *cloudOAuthInstance) GetMattermostKey() string {
	return ci.MattermostKey
}

var errTokenExpired = errors.New("token expired or revoked")

func (ci *cloudOAuthInstance) resolveJiraCloudResourceID(client http.Client) (string, error) {
	if ci.JiraResourceID != "" {
		return ci.JiraResourceID, nil
	}

	request, err := http.NewRequest(
		http.MethodGet,
		jiraOAuthAccessibleResourcesURL,
		nil,
	)
	if err != nil {
		return "", fmt.Errorf("failed to get the request")
	}

	response, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("failed to get the accessible resources: %s", err.Error())
	}

	defer response.Body.Close()

	// Check for authentication errors
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return "", errTokenExpired
	}

	contents, err := io.ReadAll(response.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read accessible resources response: %s", err.Error())
	}

	var resources JiraAccessibleResources
	if err = json.Unmarshal(contents, &resources); err != nil {
		return "", errors.Wrap(err, "failed to unmarshal JiraAccessibleResources")
	}

	return ci.selectResourceID(resources)
}

// selectResourceID picks the resource for this instance's own site. A token can
// grant access to several Jira sites in an unspecified order, and each site has
// its own project key sequences, so taking the wrong one sends reads and writes
// to one site while every link we render points at another. No match has to be
// an error rather than a guess.
func (ci *cloudOAuthInstance) selectResourceID(resources JiraAccessibleResources) (string, error) {
	if len(resources) < 1 {
		return "", errors.New("No resources are available for this Jira Cloud Account.")
	}

	wantHost := jiraURLHost(ci.JiraBaseURL)
	if wantHost == "" {
		return "", errors.Errorf("instance has an unusable Jira base URL %q", ci.JiraBaseURL)
	}

	available := make([]string, 0, len(resources))
	for _, resource := range resources {
		if jiraURLHost(resource.URL) == wantHost {
			return resource.ID, nil
		}
		available = append(available, resource.URL)
	}

	return "", errors.Errorf(
		"your Jira account does not have access to %s, only to: %s. Please use `/jira disconnect` and `/jira connect`, and authorize %s",
		ci.JiraBaseURL, strings.Join(available, ", "), ci.JiraBaseURL)
}

// jiraURLHost reduces a Jira site URL to the only part that identifies the
// site, so scheme, case, port and trailing path cannot cause a false mismatch.
func jiraURLHost(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}
