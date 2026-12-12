/*
Copyright 2018 Blindside Networks

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http:// www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/blindsidenetworks/mattermost-plugin-bigbluebutton/server/bigbluebuttonapiwrapper/helpers"

	bbbAPI "github.com/blindsidenetworks/mattermost-plugin-bigbluebutton/server/bigbluebuttonapiwrapper/api"
	"github.com/blindsidenetworks/mattermost-plugin-bigbluebutton/server/bigbluebuttonapiwrapper/dataStructs"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/segmentio/ksuid"
)

var errMeetingPostPermissionDenied = errors.New("not authorized to create a meeting in this channel")

const (
	// KV Store key prefixes.
	prefixMeeting     = "m_"
	prefixMeetingList = "m_list_"

	propKeyCreatedBy          = "created_by"
	propKeyFromWebhook        = "from_webhook"
	propKeyOverriderUsername  = "override_username"
	propKeyOverrideIconURL    = "override_icon_url"
	propKeyMeetingID          = "meeting_id"
	propKeyMeetingStatus      = "meeting_status"
	propKeyMeetingPersonal    = "meeting_personal"
	propKeyMeetingTopic       = "meeting_topic"
	propKeyMeetingDescription = "meeting_desc"
	propKeyUserCount          = "user_count"
)

func (p *Plugin) PopulateMeeting(
	m *dataStructs.MeetingRoom,
	details []string,
	description string,
	userId string,
	channelId string,
	allowRecording bool,
) error {
	if len(details) == 2 {
		m.Name_ = details[1]
	} else {
		m.Name_ = "Big Blue Button Meeting"
	}

	siteConfig := p.API.GetConfig()

	var callbackURL string
	if siteConfig.ServiceSettings.SiteURL == nil {
		return errors.New("SiteURL not set")
	}

	callbackURL = *siteConfig.ServiceSettings.SiteURL
	if !strings.HasPrefix(callbackURL, "http") {
		callbackURL = "http://" + callbackURL
	}
	parsedSiteURL, parseErr := url.Parse(callbackURL)
	if parseErr != nil {
		return fmt.Errorf("invalid Site URL: %w", parseErr)
	}

	m.MeetingID_ = GenerateRandomID()
	m.AttendeePW_ = "ap"
	m.ModeratorPW_ = "mp"
	m.Record = strconv.FormatBool(p.config().AllowRecordings && allowRecording)
	m.AllowStartStopRecording = p.config().AllowRecordings && allowRecording
	m.AutoStartRecording = false
	m.Meta = description
	RedirectUrl := *parsedSiteURL
	RedirectUrl.Path += "/plugins/bigbluebutton/redirect"
	StringRedirectUrl := RedirectUrl.String()
	m.LogoutURL = StringRedirectUrl
	m.LoopCount = 0
	m.ValidToken = GenerateRandomID()

	var recordingcallbackurl string
	Url := *parsedSiteURL
	Url.Path += "/plugins/bigbluebutton/recordingready"
	recordingcallbackurl = Url.String()
	m.Meta_bbb_recording_ready_url = recordingcallbackurl

	m.Meta_channelid = channelId

	UrlEnd := *parsedSiteURL
	UrlEnd.Path += "/plugins/bigbluebutton/meetingendedcallback/" + m.MeetingID_ + "/" + m.ValidToken
	Endmeetingcallback := UrlEnd.String()
	m.Meta_endcallbackurl = Endmeetingcallback

	m.Meta_bbb_origin = "Mattermost"
	m.Meta_bbb_origin_version = helpers.PluginVersion
	m.Meta_bbb_origin_server_name = parsedSiteURL.Hostname()

	user, err := p.API.GetUser(userId)
	if err != nil {
		return errors.New("error resolving userId")
	}
	m.Meta_dc_creator = user.Email

	return nil
}

// Returns a meeting pointer so we'll be able to manipulate its content from outside the array.
func (p *Plugin) FindMeeting(meetingId string) *dataStructs.MeetingRoom {
	meeting, _ := p.GetMeeting(meetingId)
	return meeting
}

func (p *Plugin) createStartMeetingPost(userId string, channelId string, m *dataStructs.MeetingRoom) error {
	config := p.config()
	// If config page is not set uh oh.
	if err := config.IsValid(); err != nil {
		return err
	}
	channelMember, appErr := p.API.GetChannelMember(channelId, userId)
	if appErr != nil || channelMember == nil || !p.API.HasPermissionToChannel(userId, channelId, model.PermissionCreatePost) {
		p.API.LogError("User is not allowed to create a meeting post in channel", "channelID", channelId, "userID", userId)
		return errMeetingPostPermissionDenied
	}

	post := &model.Post{
		UserId:    userId,
		ChannelId: channelId,
	}

	user, appErr := p.API.GetUser(userId)
	if appErr != nil {
		p.API.LogError("Failed to fetch user id: " + userId)
		return errors.New(appErr.Error())
	}

	post.AddProp(propKeyCreatedBy, user.Id)

	titlePrefix := ""
	if p.config().AllowExternalUsers {
		titlePrefix = ":warning: **External Users Allowed**\n\n"
	}

	attachments := []*model.MessageAttachment{
		{
			Text: titlePrefix + "Meeting created by @" + user.Username + "\n\n",
			Fields: []*model.MessageAttachmentField{
				{
					Title: "Attendees",
					Value: emptyAttendeesMessage,
					Short: false,
				},
				{
					Title: "Recording",
					Value: "",
					Short: false,
				},
				{
					Title: "",
					Value: "",
					Short: false,
				},
			},
			Actions: []*model.PostAction{
				{
					Id:    "bigBlueButtonJoinMeeting",
					Type:  postActionTypeButton,
					Name:  "Join Meeting",
					Style: "primary",
					Integration: &model.PostActionIntegration{
						URL: "/plugins/bigbluebutton/joinmeeting",
						Context: map[string]interface{}{
							meetingIDContextKey: m.MeetingID_,
						},
					},
				},
				{
					Id:    "bigBlueButtonEndMeeting",
					Type:  postActionTypeButton,
					Name:  "End Meeting",
					Style: "danger",
					Integration: &model.PostActionIntegration{
						URL: "/plugins/bigbluebutton/endmeeting",
						Context: map[string]interface{}{
							meetingIDContextKey: m.MeetingID_,
						},
					},
				},
			},
		},
	}

	if m.AllowStartStopRecording {
		attachments[0].Fields[1].Value = "Allowed"
	} else {
		attachments[0].Fields[1].Value = "Disabled"
	}

	if p.config().AllowExternalUsers {
		attachments[0].Fields = append(attachments[0].Fields,
			&model.MessageAttachmentField{
				Title: "Share URL",
				Value: fmt.Sprintf("%s/plugins/bigbluebutton/?id=%s", *p.API.GetConfig().ServiceSettings.SiteURL, m.MeetingID_),
				Short: false,
			},
		)
	}

	model.ParseMessageAttachment(post, attachments)

	post.AddProp(propKeyFromWebhook, "true")
	post.AddProp(propKeyOverriderUsername, "BigBlueButton")
	post.AddProp(propKeyOverrideIconURL, "strings.TrimSuffix(*p.API.GetConfig().ServiceSettings.SiteURL, \"/\") + \"/plugins/bigbluebutton/bbb.png\",")
	post.AddProp(propKeyMeetingID, m.MeetingID_)
	post.AddProp(propKeyMeetingStatus, "started")
	post.AddProp(propKeyMeetingPersonal, false)
	post.AddProp(propKeyMeetingTopic, m.Name_)
	post.AddProp(propKeyMeetingDescription, m.Meta)
	post.AddProp(propKeyUserCount, 0)

	postpointer, appErr := p.API.CreatePost(post)
	if appErr != nil {
		p.API.LogError("Error creating meeting post.", "channelID", channelId, "userID", userId, "error", appErr.Error())
		return errors.New(appErr.Error())
	}
	m.PostId = postpointer.Id
	return nil
}

func (p *Plugin) DeleteMeeting(meetingId string) {
	if appErr := p.API.KVDelete(prefixMeeting + meetingId); appErr != nil {
		p.API.LogError(fmt.Sprintf("Unable to delete meeting from KV store. Meeting ID: {%s}, error: {%s}", meetingId, appErr.Error()))
	}
}

func (p *Plugin) SaveMeeting(meeting *dataStructs.MeetingRoom) error {
	data, err := json.Marshal(meeting)
	if err != nil {
		p.API.LogError(fmt.Sprintf("Unable to marshal meeting for storing in KV store.Meeting ID: {%s}, error: {%s}", meeting.MeetingID_, err.Error()))
		return err
	}

	appErr := p.API.KVSet(prefixMeeting+meeting.MeetingID_, data)
	if appErr != nil {
		p.API.LogError(fmt.Sprintf("Unable to save meeting in KV store. Meeting ID: {%s}, error: {%s}", meeting.MeetingID_, appErr.Error()))
		return err
	}

	if err := p.addToMeetingList(meeting.MeetingID_); err != nil {
		return err
	}

	return nil
}

func (p *Plugin) addToMeetingList(meetingID string) error {
	meetings, err := p.GetMeetingList()
	if err != nil {
		return err
	}

	meetings = append(meetings, prefixMeeting+meetingID)
	data, err := json.Marshal(meetings)
	if err != nil {
		p.API.LogError(fmt.Sprintf("Unable to marshal meeting list. Error: {%s}", err.Error()))
		return err
	}

	if appErr := p.API.KVSet(prefixMeetingList, data); appErr != nil {
		p.API.LogError(fmt.Sprintf("Unable to save updated meeting list in KV store. Error: {%s}", appErr.Error()))
		return err
	}

	return nil
}

func (p *Plugin) GetMeetingList() ([]string, error) {
	var meetings *[]string
	data, appErr := p.API.KVGet(prefixMeetingList)
	if appErr != nil {
		p.API.LogError(fmt.Sprintf("Unable to fetch meeting list. Error: {%s}", appErr.Error()))
		return nil, appErr
	}

	// This handles the case of no data present in KV store.
	// Happens on fresh installation.
	if len(data) == 0 {
		data = []byte("[]")
	}

	if err := json.Unmarshal(data, &meetings); err != nil {
		p.API.LogError(fmt.Sprintf("Unable to deserialize meetings data. Error: {%s}", err.Error()))
		return nil, errors.New(err.Error())
	}

	return *meetings, nil
}

func (p *Plugin) GetMeeting(meetingId string) (*dataStructs.MeetingRoom, error) {
	var meeting *dataStructs.MeetingRoom

	data, appErr := p.API.KVGet(prefixMeeting + meetingId)
	if appErr != nil {
		p.API.LogError(fmt.Sprintf("Unable to fetch meeting from KV store. Error: {%s}", appErr.Error()))
		return nil, appErr
	}

	_ = json.Unmarshal(data, &meeting)
	return meeting, nil
}

func GetAttendees(meetingId string, modPw string) (int, []string) {
	var meetinginfo dataStructs.GetMeetingInfoResponse

	if _, err := bbbAPI.GetMeetingInfo(meetingId, modPw, &meetinginfo); err != nil {
		return 0, []string{}
	}
	attendeesArray := meetinginfo.Attendees.Attendees

	NumAttendees := len(attendeesArray)
	var Fullnames []string
	for i := 0; i < NumAttendees; i++ {
		Fullnames = append(Fullnames, attendeesArray[i].FullName)
	}
	return NumAttendees, Fullnames
}

func FormatSeconds(seconds int64) string {
	hours := seconds / 3600
	seconds -= 3600 * hours

	minutes := seconds / 60
	seconds -= 60 * minutes

	if hours != 0 {
		return fmt.Sprintf("%d hours, %d minutes and %d seconds", hours, minutes, seconds)
	} else if minutes != 0 {
		return fmt.Sprintf("%d minutes and %d seconds", minutes, seconds)
	}
	return fmt.Sprintf("%d seconds", seconds)
}

func GenerateRandomID() string {
	id := ksuid.New()
	return id.String()
}

func IsItemInArray(name string, array []string) bool {
	for _, word := range array {
		if word == name {
			return true
		}
	}
	return false
}

const (
	emptyAttendeesMessage = "*There are no attendees in this session*"
	postActionTypeButton  = "button"
	meetingIDContextKey   = "meetingId"
	recordingsFieldTitle  = "Recordings"
	notesFieldTitle       = "Notes"
	joinURLContextKey     = "joinURL"
)
