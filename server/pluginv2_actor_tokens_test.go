// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	jira "github.com/andygrunwald/go-jira"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost/server/public/pluginapi"
	sdk "github.com/mattermost/mattermost/server/public/pluginv2"
	pb "github.com/mattermost/mattermost/server/public/pluginv2/proto/v2"

	"github.com/mattermost/mattermost-plugin-jira/server/utils/types"
)

// attachmentClient uploads attachments to a test server. Its other calls are those of testClient.
type attachmentClient struct {
	testClient
	jira     JiraClient
	comments chan string
}

func (c attachmentClient) AddComment(string, *jira.Comment) (*jira.Comment, error) {
	return &jira.Comment{ID: "comment-1"}, nil
}

func (c attachmentClient) AddAttachment(mmClient pluginapi.Client, issueKey, fileID string, maxSize types.ByteSize) (string, string, string, error) {
	return c.jira.AddAttachment(mmClient, issueKey, fileID, maxSize)
}

func (c attachmentClient) UpdateComment(_ string, comment *jira.Comment) (*jira.Comment, error) {
	c.comments <- comment.Body
	return comment, nil
}

type attachmentInstance struct {
	*testInstance
	client Client
}

func (i attachmentInstance) GetClient(*Connection) (Client, error) { return i.client, nil }

type attachmentInstanceStore struct {
	InstanceStore
	instance Instance
}

func (s attachmentInstanceStore) LoadInstance(types.ID) (Instance, error) { return s.instance, nil }

func TestPluginV2_AttachCommentActsAsTheUser(t *testing.T) {
	adapter, gw := newConnectedPluginV2(t)
	gw.Posts["post-1"].UserId = "1"
	gw.Posts["post-1"].FileIds = []string{"file-1", "file-1"}
	gw.Users["1"] = &pb.UserResponse{Id: "1", Username: "alice"}
	gw.ChannelMembers["chan-1:1"] = &pb.ChannelMemberResponse{ChannelId: "chan-1", UserId: "1"}

	// The first upload waits for the request to end, so the second file is read after that.
	requestEnded := make(chan struct{})
	jiraServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-requestEnded
		_, _ = w.Write([]byte(`[{"filename":"notes.txt"}]`))
	}))
	t.Cleanup(jiraServer.Close)
	jiraClient, err := jira.NewClient(nil, jiraServer.URL)
	require.NoError(t, err)

	p := adapter.plugin
	client := attachmentClient{jira: JiraClient{Jira: jiraClient}, comments: make(chan string, 1)}
	instance := &testInstance{InstanceCommon: *testInstance1.Common()}
	instance.Plugin = p
	p.client = pluginapi.NewClient(p.API, p.Driver)
	p.initializeRouter()
	p.instanceStore = attachmentInstanceStore{InstanceStore: p.getMockInstanceStoreKV(1), instance: attachmentInstance{testInstance: instance, client: client}}
	p.userStore = getMockUserStoreKV()
	p.updateConfig(func(conf *config) {
		conf.mattermostSiteURL = "https://mm.example.com"
		conf.maxAttachmentSize = 100
	})

	req := httptest.NewRequest(http.MethodPost, makeAPIRoute(routeAPIAttachCommentToIssue),
		strings.NewReader(`{"post_id":"post-1","issueKey":"`+existingIssueKey+`","instance_id":"`+mockInstance1URL+`"}`))
	req.Header.Set("Mattermost-User-Id", "1")
	req.Header.Set(sdk.ActorTokenHeader, "token-of-user-1")
	w := httptest.NewRecorder()
	adapter.ServeHTTP(w, req)
	close(requestEnded)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	posts := gw.CallsFor("CreatePost")
	require.Len(t, posts, 1)
	require.Equal(t, "1", posts[0].Request.(*pb.CreatePostRequest).GetUserId())
	require.Equal(t, "token-of-user-1", posts[0].ActorToken)

	select {
	case <-client.comments:
	case <-time.After(5 * time.Second):
		t.Fatal("the attachments did not reach Jira")
	}
	files := gw.CallsFor("GetFile")
	require.Len(t, files, 2)
	for _, file := range files {
		require.Equal(t, "token-of-user-1", file.ActorToken)
	}
	require.Empty(t, adapter.ensureAPI().tokens.get("1"), "the token must not outlive the request")
}

func TestActorTokens_ParallelRequests(t *testing.T) {
	var tokens actorTokens
	endFirst := tokens.begin("user-1", "first")
	endSecond := tokens.begin("user-1", "second")
	endFirst()
	require.Equal(t, "second", tokens.get("user-1"))
	require.Empty(t, tokens.get("bot-1"))
	endSecond()
	require.Empty(t, tokens.get("user-1"))
}
