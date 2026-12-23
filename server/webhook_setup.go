// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
)

const (
	jiraWebhooksPath    = "rest/webhooks/1.0/webhook"
	webhookSetupName    = "Mattermost"
	webhookSetupTimeout = 25 * time.Second
)

// requiredWebhookEvents are the Jira webhook events the plugin's subscriptions and events use.
var requiredWebhookEvents = []string{
	"jira:issue_created",
	"jira:issue_updated",
	"jira:issue_deleted",
	"comment_created",
	"comment_updated",
	"comment_deleted",
}

var (
	errWebhookSetupNoAdminToken  = errors.New("managing webhooks on Jira Cloud requires the Admin API Token and Admin Email in the plugin settings")
	errWebhookSetupNotConnected  = errors.New("managing webhooks on Jira Server and Data Center requires a Jira administrator's connected account")
	errWebhookSetupMissingHookID = errors.New("Jira did not return the webhook ID")
)

type jiraWebhookConfig struct {
	Self        string            `json:"self,omitempty"`
	Name        string            `json:"name"`
	URL         string            `json:"url"`
	Events      []string          `json:"events"`
	Filters     map[string]string `json:"filters,omitempty"`
	ExcludeBody bool              `json:"excludeBody"`
	Enabled     bool              `json:"enabled"`
}

type webhookStatus struct {
	Configured    bool
	ID            int64
	Name          string
	Enabled       bool
	SecretCurrent bool
	MissingEvents []string
}

func (s webhookStatus) healthy() bool {
	return s.Configured && s.Enabled && s.SecretCurrent && len(s.MissingEvents) == 0
}

type webhookRequest func(method, path string, body, dest any) error

// webhookSetup checks and repairs the instance's subscription webhook in Jira.
type webhookSetup struct {
	url    string
	secret string
	do     webhookRequest
}

// newWebhookSetup picks the credentials for the webhooks API: Jira Cloud only accepts the admin
// API token there, while Server and Data Center accept a Jira administrator's connection.
func (p *Plugin) newWebhookSetup(instance Instance, client Client) (*webhookSetup, error) {
	setup := &webhookSetup{
		url:    p.getSubscriptionsWebhookURL(instance.GetID()),
		secret: p.getConfig().Secret,
	}
	switch {
	case instance.Common().IsCloudInstance():
		if !p.hasAdminAPIToken(instance) {
			return nil, errWebhookSetupNoAdminToken
		}
		setup.do = p.adminTokenRequest(instance)
	case client != nil:
		setup.do = client.RESTDoRaw
	default:
		return nil, errWebhookSetupNotConnected
	}
	return setup, nil
}

func (p *Plugin) adminTokenRequest(instance Instance) webhookRequest {
	return func(method, apiPath string, body, dest any) error {
		var reader io.Reader
		if body != nil {
			data, err := json.Marshal(body)
			if err != nil {
				return err
			}
			reader = bytes.NewReader(data)
		}
		req, err := http.NewRequest(method, strings.TrimRight(instance.GetJiraBaseURL(), "/")+"/"+apiPath, reader)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := p.doAdminAPITokenRequest(p.instanceHTTPClient(instance, webhookSetupTimeout), req, instance)
		if err != nil {
			return RESTError{err, http.StatusBadGateway}
		}
		defer resp.Body.Close()

		if resp.StatusCode >= http.StatusMultipleChoices {
			message, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			return RESTError{errors.Errorf("Jira returned %d: %s", resp.StatusCode, strings.TrimSpace(string(message))), resp.StatusCode}
		}
		if dest == nil {
			return nil
		}
		return json.NewDecoder(resp.Body).Decode(dest)
	}
}

func (s *webhookSetup) status() (webhookStatus, error) {
	hook, err := s.find()
	if err != nil || hook == nil {
		return webhookStatus{}, err
	}
	return s.statusOf(hook), nil
}

// ensure creates the webhook, or enables it and fixes its URL and events. It reports whether it
// created or updated a webhook.
func (s *webhookSetup) ensure() (status webhookStatus, created, updated bool, err error) {
	hook, err := s.find()
	if err != nil {
		return webhookStatus{}, false, false, err
	}

	if hook == nil {
		want := jiraWebhookConfig{
			Name:    webhookSetupName,
			URL:     s.url,
			Events:  requiredWebhookEvents,
			Enabled: true,
		}
		var out jiraWebhookConfig
		if err = s.do(http.MethodPost, jiraWebhooksPath, want, &out); err != nil {
			return webhookStatus{}, false, false, err
		}
		if out.Self == "" {
			return webhookStatus{}, true, false, errWebhookSetupMissingHookID
		}
		want.Self = out.Self
		return s.statusOf(&want), true, false, nil
	}

	status = s.statusOf(hook)
	if status.healthy() {
		return status, false, false, nil
	}
	if status.ID == 0 {
		return status, false, false, errWebhookSetupMissingHookID
	}
	want := *hook
	want.Self = ""
	want.URL = s.url
	want.Enabled = true
	want.Events = append(slices.Clone(hook.Events), status.MissingEvents...)
	if err = s.do(http.MethodPut, jiraWebhooksPath+"/"+strconv.FormatInt(status.ID, 10), want, nil); err != nil {
		return status, false, false, err
	}
	want.Self = hook.Self
	return s.statusOf(&want), false, true, nil
}

// find returns the webhook that points at this plugin, preferring one that needs no repair.
func (s *webhookSetup) find() (*jiraWebhookConfig, error) {
	var hooks []jiraWebhookConfig
	if err := s.do(http.MethodGet, jiraWebhooksPath, nil, &hooks); err != nil {
		return nil, err
	}
	var found *jiraWebhookConfig
	for i := range hooks {
		hook := &hooks[i]
		if !sameWebhookEndpoint(hook.URL, s.url) {
			continue
		}
		if s.statusOf(hook).healthy() {
			return hook, nil
		}
		if found == nil {
			found = hook
		}
	}
	return found, nil
}

func (s *webhookSetup) statusOf(hook *jiraWebhookConfig) webhookStatus {
	status := webhookStatus{
		Configured: true,
		Name:       hook.Name,
		Enabled:    hook.Enabled,
	}
	status.ID, _ = strconv.ParseInt(path.Base(hook.Self), 10, 64)
	if u, err := url.Parse(hook.URL); err == nil {
		status.SecretCurrent = s.secret != "" && u.Query().Get("secret") == s.secret
	}
	for _, event := range requiredWebhookEvents {
		if !slices.Contains(hook.Events, event) {
			status.MissingEvents = append(status.MissingEvents, event)
		}
	}
	return status
}

// sameWebhookEndpoint compares webhook URLs without their query, which holds the secret.
func sameWebhookEndpoint(a, b string) bool {
	ua, errA := url.Parse(strings.TrimSpace(a))
	ub, errB := url.Parse(strings.TrimSpace(b))
	if errA != nil || errB != nil {
		return false
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) &&
		strings.EqualFold(ua.Host, ub.Host) &&
		strings.TrimRight(ua.Path, "/") == strings.TrimRight(ub.Path, "/")
}
