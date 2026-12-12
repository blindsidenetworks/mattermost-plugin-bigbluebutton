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
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/blindsidenetworks/mattermost-plugin-bigbluebutton/server/mattermost"

	bbbAPI "github.com/blindsidenetworks/mattermost-plugin-bigbluebutton/server/bigbluebuttonapiwrapper/api"
	"github.com/blindsidenetworks/mattermost-plugin-bigbluebutton/server/bigbluebuttonapiwrapper/dataStructs"
	"github.com/mattermost/mattermost/server/public/model"
)

const (
	externalUsernameMaxLength = 128

	propKeyRecordingStatus = "recording_status"
	propKeyIsPublished     = "is_published"
	propKeyRecordID        = "record_id"
	propKeyRecordingURL    = "recording_url"
	propKeyImages          = "images"
	propKeyNotes           = "notes"
	propKeyNotesURL        = "notes_url"
	propKeyAttendees       = "attendees"
	propKeyDuration        = "duration"
	propKeyEndedBy         = "ended_by"
	propKeyIsDeleted       = "is_deleted"
	propKeyRecordStatus    = "record_status"

	wsEventJoinOpenMeeting = "open_meeting"
)

type RequestCreateMeetingJSON struct {
	UserId         string `json:"user_id"`
	ChannelId      string `json:"channel_id"`
	Topic          string `json:"title"`
	Desc           string `json:"description"`
	AllowRecording bool   `json:"allow_recording"`
}

type ButtonRequestJSON struct {
	UserId    string `json:"user_id"`
	MeetingId string `json:"meeting_id"`
	IsMod     string `json:"is_mod"`
}

type ButtonResponseJSON struct {
	Url string `json:"url"`
}

type AttendeesRequestJSON struct {
	MeetingId string `json:"meeting_id"`
}

type AttendeesResponseJSON struct {
	Num       int      `json:"num"`
	Attendees []string `json:"attendees"`
}

type joinInviteRequest struct {
	UserID    string `json:"user_id"`
	MeetingID string `json:"meeting_id"`
}

func (p *Plugin) Loopthroughrecordings() {
	meetingsWaitingforRecordings, err := p.GetRecordingWaitingList()
	if err != nil {
		return
	}

	for _, meetingID := range meetingsWaitingforRecordings {
		meeting, err := p.GetMeetingWaitingForRecording(meetingID)
		if err != nil || meeting == nil {
			_ = p.RemoveMeetingWaitingForRecording(meetingID)
			continue
		}

		// TODO Harshil Sharma: explore better alternative of waiting for specific count of re-tries
		// instead of duration of re-tries.
		if meeting.LoopCount > 5 {
			_ = p.RemoveMeetingWaitingForRecording(meeting.MeetingID_)
			continue
		}

		recordingsresponse, _, _ := bbbAPI.GetRecordings(meeting.MeetingID_, "", "")
		if recordingsresponse.ReturnCode == "SUCCESS" {
			if len(recordingsresponse.Recordings.Recording) == 0 {
				meeting.LoopCount += 1
				if err := p.saveMeetingForRecording(meeting); err != nil {
					p.API.LogError("error occurred updating meeting loop count", "meetingID", meeting.MeetingID_, "error", err.Error())
				}

				continue
			}

			if len(recordingsresponse.Recordings.Recording) > 0 {
				postID := meeting.PostId
				if postID == "" {
					p.API.LogError("post not found for meeting", "meetingID", meeting.MeetingID_)
					_ = p.RemoveMeetingWaitingForRecording(meeting.MeetingID_)
					continue
				}

				post, _ := p.API.GetPost(postID)
				post.Message = "#BigBlueButton #recording"
				post.AddProp(propKeyRecordStatus, "COMPLETE")
				post.AddProp(propKeyIsPublished, "true")

				attachments := post.Attachments()
				recordingsAdded := false

				for _, playback := range recordingsresponse.Recordings.Recording[0].Playback.Format {
					switch playback.Type {
					case "presentation":
						post.AddProp(propKeyRecordID, recordingsresponse.Recordings.Recording[0].RecordID)
						post.AddProp(propKeyRecordingURL, playback.Url)
						post.AddProp(propKeyImages, strings.Join(playback.Images, ", "))

						attachments[0].Fields = append(attachments[0].Fields, &model.MessageAttachmentField{
							Title: recordingsFieldTitle,
							Value: fmt.Sprintf("[Click to view recordings](%s)", playback.Url),
							Short: true,
						})

						recordingsAdded = true
					case "notes":
						post.AddProp(propKeyNotes, true)
						post.AddProp(propKeyNotesURL, playback.Url)

						attachments[0].Fields = append(attachments[0].Fields, &model.MessageAttachmentField{
							Title: notesFieldTitle,
							Value: fmt.Sprintf("[Click to view notes](%s)", playback.Url),
						})

						recordingsAdded = true
					}
				}

				if recordingsAdded {
					meetingAttachment := attachments[0]
					attachments = []*model.MessageAttachment{
						meetingAttachment,
						{
							Actions: []*model.PostAction{
								{
									Id:    "toggleRecordingVisibility",
									Type:  postActionTypeButton,
									Name:  "Make Recording Invisible",
									Style: "primary",
									Integration: &model.PostActionIntegration{
										URL: "/plugins/bigbluebutton/publishrecordings",
										Context: map[string]interface{}{
											"publish":    "false",
											"meeting_id": meetingID,
											"record_id":  recordingsresponse.Recordings.Recording[0].RecordID,
										},
									},
								},
								{
									Id:    "deleteRecordings",
									Type:  postActionTypeButton,
									Name:  "Delete Recordings",
									Style: "danger",
									Integration: &model.PostActionIntegration{
										URL: "/plugins/bigbluebutton/deleterecordingsconfirmation",
										Context: map[string]interface{}{
											"meeting_id": meetingID,
											"record_id":  recordingsresponse.Recordings.Recording[0].RecordID,
										},
									},
								},
							},
						},
					}
				}

				model.ParseMessageAttachment(post, attachments)

				if _, err := p.API.UpdatePost(post); err == nil {
					_ = p.RemoveMeetingWaitingForRecording(meeting.MeetingID_)
				}
			}
		} else {
			meeting.LoopCount += 1
			if err := p.saveMeetingForRecording(meeting); err != nil {
				p.API.LogError("error occurred updating loop count for meeting recording", "meetingID", meeting.MeetingID_, "error", err.Error())
				continue
			}
		}
	}
}

// Create meeting doesn't call the BBB api to start a meeting
// Only populates the meeting with details. Meeting is started when first person joins.
func (p *Plugin) handleCreateMeeting(w http.ResponseWriter, r *http.Request) {
	// reads in information to create a meeting from client inside
	// whats being read in is the stuff in RequestCreateMeetingJSON
	body, _ := io.ReadAll(r.Body)
	defer r.Body.Close()
	var request RequestCreateMeetingJSON
	if err := json.Unmarshal(body, &request); err != nil {
		http.Error(w, "invalid create meeting request", http.StatusBadRequest)
		return
	}
	request.UserId = r.Header.Get(userIDHeaderName)

	meetingpointer := new(dataStructs.MeetingRoom)
	var err error
	if request.Topic == "" {
		err = p.PopulateMeeting(meetingpointer, nil, request.Desc, request.UserId, request.ChannelId, request.AllowRecording)
	} else {
		err = p.PopulateMeeting(meetingpointer, []string{"create", request.Topic}, request.Desc, request.UserId, request.ChannelId, request.AllowRecording)
	}

	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}

	// Create the meeting post only when the authenticated user has channel access.
	if err := p.createStartMeetingPost(request.UserId, request.ChannelId, meetingpointer); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, errMeetingPostPermissionDenied) {
			status = http.StatusForbidden
		}
		http.Error(w, err.Error(), status)
		return
	}

	// add our newly created meeting to our array of meetings
	if saveMeetingErr := p.SaveMeeting(meetingpointer); saveMeetingErr != nil {
		http.Error(w, saveMeetingErr.Error(), http.StatusInternalServerError)
		return
	}

	toUserID, show, err := p.shouldShowCallPopup(request.UserId, request.ChannelId)
	if err == nil && show {
		p.sendCallAlert(meetingpointer.MeetingID_, request.UserId, toUserID)
	}

	w.WriteHeader(http.StatusOK)
}

func (p *Plugin) handleJoinInvite(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	defer r.Body.Close()

	var payload *joinInviteRequest
	if err := json.Unmarshal(body, &payload); err != nil {
		p.API.LogError("Error occurred unmarshalling join invite request body. Error: " + err.Error())
		http.Error(w, "invalid join invite request", http.StatusBadRequest)
		return
	}
	if payload == nil {
		http.Error(w, "invalid join invite request", http.StatusBadRequest)
		return
	}
	payload.UserID = r.Header.Get(userIDHeaderName)

	joinURL, err := p.foo(payload.MeetingID, payload.UserID)
	if err != nil {
		p.API.LogError("Error occurred fetching join URL when joining meeting invite", "error", err.Error())
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	response := map[string]string{
		joinURLContextKey: joinURL,
	}
	data, err := json.Marshal(response)
	if err != nil {
		p.API.LogError("Error occurred marshaling join meeting response", "error", err.Error())
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

func (p *Plugin) foo(meetingID, userID string) (string, error) {
	meetingpointer := p.FindMeeting(meetingID)

	if meetingpointer == nil {
		return "", errors.New("meeting not found")
	}

	// check if meeting has actually been created and can be joined
	if !meetingpointer.Created {
		if _, err := bbbAPI.CreateMeeting(meetingpointer); err != nil {
			p.API.LogError("Error occurred in creating meeting when joining. Error: " + err.Error())
			return "", err
		}

		meetingpointer.Created = true
		var fullMeetingInfo dataStructs.GetMeetingInfoResponse

		// this is used to get the InternalMeetingID
		if _, err := bbbAPI.GetMeetingInfo(meetingID, meetingpointer.ModeratorPW_, &fullMeetingInfo); err != nil {
			p.API.LogError("Error occurred in fetching meeting when joining. Error: " + err.Error())
			return "", err
		}

		meetingpointer.InternalMeetingId = fullMeetingInfo.InternalMeetingID
		meetingpointer.CreatedAt = time.Now().Unix()
	}

	user, _ := p.API.GetUser(userID)
	username := user.Username

	// golang doesnt have sets so have to iterate through array to check if meeting participant is already in meeeting
	if !IsItemInArray(username, meetingpointer.AttendeeNames) {
		meetingpointer.AttendeeNames = append(meetingpointer.AttendeeNames, username)
	}

	if err := p.SaveMeeting(meetingpointer); err != nil {
		p.API.LogError("Error occurred updating meeting info in handleJoinMeeting. Error: " + err.Error())
	}

	var participant = dataStructs.Participants{} // set participant as an empty struct of type Participants
	participant.FullName_ = user.GetFullName()
	if len(participant.FullName_) == 0 {
		participant.FullName_ = user.Username
	}

	participant.MeetingID_ = meetingID

	post, appErr := p.API.GetPost(meetingpointer.PostId)
	if appErr != nil {
		p.API.LogError("Error cocurred getting meeting post", "error", appErr.Error())
		return "", errors.New(appErr.Error())
	}
	config := p.config()
	if config.AdminOnly {
		participant.Password_ = meetingpointer.AttendeePW_
		if post.UserId == userID {
			participant.Password_ = meetingpointer.ModeratorPW_ // the creator of a room is always moderator
		} else {
			for _, role := range user.GetRoles() {
				if role == "SYSTEM_ADMIN" || role == "TEAM_ADMIN" {
					participant.Password_ = meetingpointer.ModeratorPW_
					break
				}
			}
		}
	} else {
		participant.Password_ = meetingpointer.ModeratorPW_ // make everyone in channel a mod
	}

	joinURL, err := bbbAPI.GetJoinURL(&participant)
	if err != nil {
		p.API.LogError("Error occurred generating meeting join URL", "error", err.Error())
		return "", err
	}

	Length, attendantsarray := GetAttendees(meetingID, meetingpointer.ModeratorPW_)
	// we immediately add our current attendee thats trying to join the meeting
	// to avoid the delay
	attendantsarray = append(attendantsarray, username)
	post.AddProp(propKeyUserCount, Length+1)

	slackAttachments := post.Attachments()

	uniqueAttendees := map[string]bool{}
	for _, user := range attendantsarray {
		uniqueAttendees[user] = true
	}

	if slackAttachments[0].Fields[0].Value != emptyAttendeesMessage {
		for _, user := range strings.Split(slackAttachments[0].Fields[0].Value.(string), ", ") {
			username := strings.TrimLeft(user, "@")
			uniqueAttendees[username] = true
		}
	}

	uniqueAttendeesList := []string{}
	for user := range uniqueAttendees {
		uniqueAttendeesList = append(uniqueAttendeesList, user)
	}

	post.AddProp(propKeyAttendees, strings.Join(uniqueAttendeesList, ","))
	slackAttachments[0].Fields[0].Title = fmt.Sprintf("Attendees (%d)", len(uniqueAttendeesList))
	slackAttachments[0].Fields[0].Value = "@" + strings.Join(uniqueAttendeesList, ", @")
	model.ParseMessageAttachment(post, slackAttachments)

	if _, appErr := p.API.UpdatePost(post); appErr != nil {
		p.API.LogError("Error occurred updating meeting post during user joining it. Error: " + appErr.Error())
		return "", errors.New(appErr.Error())
	}

	return joinURL, nil
}

func (p *Plugin) handleJoinMeeting(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	defer r.Body.Close()

	var request *model.PostActionIntegrationRequest
	if err := json.Unmarshal(body, &request); err != nil {
		p.API.LogError("Error occurred unmarshalling join meeting request body. Error: " + err.Error())
		http.Error(w, "invalid join meeting request", http.StatusBadRequest)
		return
	}
	if request == nil {
		http.Error(w, "invalid join meeting request", http.StatusBadRequest)
		return
	}
	request.UserId = r.Header.Get(userIDHeaderName)

	p.API.SendEphemeralPost(request.UserId, &model.Post{
		ChannelId: request.ChannelId,
		Type:      model.PostTypeEphemeral,
		RootId:    request.PostId,
		Message:   "Generating meeting link...",
	})

	meetingID, ok := request.Context[meetingIDContextKey].(string)
	if !ok || meetingID == "" {
		http.Error(w, "meeting ID is required", http.StatusBadRequest)
		return
	}
	meetingpointer := p.FindMeeting(meetingID)
	if meetingpointer == nil {
		http.Error(w, "meeting not found", http.StatusNotFound)
		return
	}
	joinURL, err := p.foo(meetingID, request.UserId)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	p.sendOpenMeetingWSEvent(joinURL, request.UserId, request.ChannelId)

	myresp := ButtonResponseJSON{
		Url: joinURL,
	}
	userJson, _ := json.Marshal(myresp)
	p.API.SendEphemeralPost(request.UserId, &model.Post{
		ChannelId: request.ChannelId,
		Type:      model.PostTypeEphemeral,
		RootId:    request.PostId,
		Message:   fmt.Sprintf("Join the BBB meeting [here](%s)", joinURL),
	})

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(userJson)
}

func (p *Plugin) sendOpenMeetingWSEvent(joinURL, userID, channelID string) {
	payload := map[string]interface{}{
		joinURLContextKey: joinURL,
		"channelID":       channelID,
	}

	broadcast := &model.WebsocketBroadcast{
		UserId:                userID,
		ChannelId:             channelID,
		ContainsSensitiveData: true,
	}

	p.API.PublishWebSocketEvent(wsEventJoinOpenMeeting, payload, broadcast)
}

func (p *Plugin) handleJoinMeetingExternalUser(w http.ResponseWriter, r *http.Request) {
	if !p.config().AllowExternalUsers {
		http.Error(w, "", http.StatusNotFound)
		return
	}

	body, _ := io.ReadAll(r.Body)
	defer r.Body.Close()

	var request map[string]string
	if err := json.Unmarshal(body, &request); err != nil {
		p.API.LogError("Error occurred unmarshalling join meeting request body. Error: " + err.Error())
		return
	}

	meetingID := request[meetingIDContextKey]

	meetingpointer := p.FindMeeting(meetingID)

	if meetingpointer == nil {
		myresp := ButtonResponseJSON{
			Url: "error",
		}
		userJson, _ := json.Marshal(myresp)
		_, _ = w.Write(userJson)
		return
	}

	// check if meeting has actually been created and can be joined
	if !meetingpointer.Created {
		if _, err := bbbAPI.CreateMeeting(meetingpointer); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		meetingpointer.Created = true
		var fullMeetingInfo dataStructs.GetMeetingInfoResponse

		// this is used to get the InternalMeetingID
		if _, err := bbbAPI.GetMeetingInfo(meetingID, meetingpointer.ModeratorPW_, &fullMeetingInfo); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		meetingpointer.InternalMeetingId = fullMeetingInfo.InternalMeetingID
		meetingpointer.CreatedAt = time.Now().Unix()
	}

	username := request["name"]
	if len(username) > externalUsernameMaxLength {
		username = username[:externalUsernameMaxLength-1]
	}

	// golang doesnt have sets so have to iterate through array to check if meeting participant is already in meeeting
	if !IsItemInArray(username, meetingpointer.AttendeeNames) {
		meetingpointer.AttendeeNames = append(meetingpointer.AttendeeNames, username)
	}

	var participant = dataStructs.Participants{} // set participant as an empty struct of type Participants
	participant.FullName_ = username
	if len(participant.FullName_) == 0 {
		participant.FullName_ = username
	}

	participant.MeetingID_ = meetingID

	post, appErr := p.API.GetPost(meetingpointer.PostId)
	if appErr != nil {
		http.Error(w, appErr.Error(), appErr.StatusCode)
		return
	}
	participant.Password_ = meetingpointer.AttendeePW_
	joinURL, err := bbbAPI.GetJoinURL(&participant)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	Length, attendantsarray := GetAttendees(meetingID, meetingpointer.ModeratorPW_)
	// we immediately add our current attendee thats trying to join the meeting
	// to avoid the delay
	attendantsarray = append(attendantsarray, fmt.Sprintf("%s (**External**)", username))
	post.AddProp(propKeyUserCount, Length+1)

	slackAttachments := post.Attachments()

	uniqueAttendees := map[string]bool{}
	for _, user := range attendantsarray {
		uniqueAttendees[user] = true
	}

	if slackAttachments[0].Fields[0].Value != emptyAttendeesMessage {
		for _, user := range strings.Split(slackAttachments[0].Fields[0].Value.(string), ", ") {
			username := strings.TrimLeft(user, "@")
			uniqueAttendees[username] = true
		}
	}

	uniqueAttendeesList := []string{}
	for user := range uniqueAttendees {
		uniqueAttendeesList = append(uniqueAttendeesList, user)
	}

	post.AddProp(propKeyAttendees, strings.Join(uniqueAttendeesList, ","))
	slackAttachments[0].Fields[0].Title = fmt.Sprintf("Attendees (%d)", len(uniqueAttendeesList))
	slackAttachments[0].Fields[0].Value = strings.Join(uniqueAttendeesList, ", @")
	model.ParseMessageAttachment(post, slackAttachments)

	if _, err := p.API.UpdatePost(post); err != nil {
		p.API.LogError("Error occurred updating meeting post during user joining it. Error: " + err.Error())
		http.Error(w, err.Error(), err.StatusCode)
		return
	}

	response := map[string]string{
		joinURLContextKey: joinURL,
	}
	responseData, _ := json.Marshal(response)

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(responseData)
}

// this method is responsible for updating meeting has ended inside mattermost when
// we end our meeting from inside BigBlueButton.
func (p *Plugin) handleImmediateEndMeetingCallback(w http.ResponseWriter, r *http.Request) {
	pathComponents := strings.Split(r.URL.Path, "/")

	if len(pathComponents) != 4 {
		p.API.LogError("incorrect meeting end callback URL encountered. URL: " + r.URL.String())
		http.Error(w, "incorrect meeting end callback URL encountered", http.StatusInternalServerError)
		return
	}

	validation := pathComponents[len(pathComponents)-1]
	meetingid := pathComponents[len(pathComponents)-2]

	meetingpointer := p.FindMeeting(meetingid)
	if meetingpointer == nil || meetingpointer.ValidToken != validation {
		http.Error(w, "Validation token mismatch", http.StatusForbidden)
		w.WriteHeader(http.StatusForbidden)
		return
	}

	post, err := p.API.GetPost(meetingpointer.PostId)
	if err != nil {
		p.API.LogError(err.Error())
		http.Error(w, err.Error(), err.StatusCode)
		return
	}
	if meetingpointer.EndedAt == 0 {
		meetingpointer.EndedAt = time.Now().Unix()
	}

	if err := p.AddMeetingWaitingForRecording(meetingpointer); err != nil {
		p.API.LogError(err.Error())
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	post.AddProp(propKeyMeetingStatus, "ENDED")
	post.AddProp(propKeyAttendees, strings.Join(meetingpointer.AttendeeNames, ","))
	timediff := meetingpointer.EndedAt - meetingpointer.CreatedAt
	durationstring := FormatSeconds(timediff)
	post.AddProp(propKeyDuration, durationstring)

	attachments := []*model.MessageAttachment{
		{
			Title: "**Meeting Ended**",
			Fields: []*model.MessageAttachmentField{
				{
					Title: "Date Started At",
					Value: time.Unix(meetingpointer.CreatedAt, 0).Format("Jan _2 at 3:04 PM"),
					Short: true,
				},
				{
					Title: "Duration",
					Value: FormatSeconds(timediff),
					Short: false,
				},
				{
					Title: "Attendees",
					Value: "@" + strings.Join(meetingpointer.AttendeeNames, ", @"),
					Short: false,
				},
			},
		},
	}

	endedByUserId := post.GetProp(propKeyEndedBy)
	if endedByUserId != nil {
		user, err := p.API.GetUser(endedByUserId.(string))
		if err != nil {
			msg := "Error occurred fetching user. UserID: " + endedByUserId.(string) + ", error: " + err.Error()
			p.API.LogError(msg)
			http.Error(w, msg, err.StatusCode)
			return
		}

		attachments[0].Fields = append(
			[]*model.MessageAttachmentField{
				{
					Title: "Ended By",
					Value: "@" + user.Username,
					Short: false,
				},
			}, attachments[0].Fields...,
		)
	}

	model.ParseMessageAttachment(post, attachments)
	if _, err := p.API.UpdatePost(post); err != nil {
		p.API.LogError(fmt.Sprintf("Unable to update post. Error: {%s}", err.Error()))
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	p.API.LogInfo("MM")
	w.WriteHeader(http.StatusOK)
}

// when user clicks endmeeting button inside Mattermost.
func (p *Plugin) handleEndMeeting(w http.ResponseWriter, r *http.Request) {
	mattermost.API.LogInfo("Processing End Meeting Request")

	body, _ := io.ReadAll(r.Body)
	defer r.Body.Close()
	var request *model.PostActionIntegrationRequest
	if err := json.Unmarshal(body, &request); err != nil || request == nil {
		http.Error(w, "invalid end meeting request", http.StatusBadRequest)
		return
	}
	request.UserId = r.Header.Get(userIDHeaderName)

	meetingID, ok := request.Context[meetingIDContextKey].(string)
	if !ok || meetingID == "" {
		http.Error(w, "meeting ID is required", http.StatusBadRequest)
		return
	}
	meetingpointer := p.FindMeeting(meetingID)
	if meetingpointer == nil {
		response, _ := json.Marshal(model.PostActionIntegrationResponse{EphemeralText: "meeting has already ended"})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
		return
	}

	post, err := p.API.GetPost(meetingpointer.PostId)
	if err != nil {
		http.Error(w, err.Error(), err.StatusCode)
		p.API.LogError(err.Error())
		return
	}

	// only the meeting creator can end the meeting
	if post.GetProp(propKeyCreatedBy) != request.UserId {
		p.API.SendEphemeralPost(request.UserId, &model.Post{
			ChannelId: request.ChannelId,
			Message:   "You cannot end this meeting. Only the meeting creator can end the meeting.",
		})
		http.Error(w, "only the meeting creator and end the meeting", http.StatusForbidden)
		return
	}

	user, err := p.API.GetUser(request.UserId)
	if err != nil {
		http.Error(w, err.Error(), err.StatusCode)
		p.API.LogError(err.Error())
		return
	}

	post.AddProp(propKeyEndedBy, user.Id)

	if _, err := bbbAPI.EndMeeting(meetingpointer.MeetingID_, meetingpointer.ModeratorPW_); err != nil {
		var myresp model.PostActionIntegrationResponse
		running, err := bbbAPI.IsMeetingRunning(meetingID)
		if err != nil {
			p.API.LogError("Error occurred checking meeting running status.", "error", err.Error())
			myresp = model.PostActionIntegrationResponse{
				EphemeralText: "error occurred checking meeting running status.",
			}

			response, _ := json.Marshal(myresp)
			_, _ = w.Write(response)
			return
		}

		if !running {
			if err := p.cleanupForEndMeeting(post); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			myresp = model.PostActionIntegrationResponse{
				EphemeralText: "meeting has already ended",
			}
		} else {
			myresp = model.PostActionIntegrationResponse{
				EphemeralText: "could not end meeting.",
			}
		}

		response, _ := json.Marshal(myresp)
		_, _ = w.Write(response)
		return
	}

	mattermost.API.LogInfo("Meeting Ended")
	if meetingpointer.EndedAt == 0 {
		meetingpointer.EndedAt = time.Now().Unix()
	}

	if err := p.AddMeetingWaitingForRecording(meetingpointer); err != nil {
		p.API.LogError("Error occurred adding meeting for recording after manually endining it. Error: " + err.Error())
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	response := model.PostActionIntegrationResponse{
		Update:           nil,
		EphemeralText:    "",
		SkipSlackParsing: false,
	}

	rawResponse, _ := json.Marshal(response)
	_, _ = w.Write(rawResponse)
	w.WriteHeader(http.StatusOK)
}

func (p *Plugin) cleanupForEndMeeting(post *model.Post) error {
	attachments := post.Attachments()
	attachments[0].Fields = append(
		[]*model.MessageAttachmentField{{
			Title: "Meeting Ended",
			Value: "",
			Short: false,
		}},
		attachments[0].Fields...,
	)
	attachments[0].Actions = nil
	model.ParseMessageAttachment(post, attachments)
	if _, err := p.API.UpdatePost(post); err != nil {
		msg := "Error occurred updating post for cleaning up actions on manual end. PostID: " + post.Id + " error: " + err.Error()
		p.API.LogError(msg)
		return errors.New(msg)
	}

	return nil
}

func (p *Plugin) handleIsMeetingRunning(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	defer r.Body.Close()

	var request ButtonRequestJSON
	_ = json.Unmarshal(body, &request)
	meetingID := request.MeetingId

	resp, _ := bbbAPI.IsMeetingRunning(meetingID)

	myresp := isRunningResponseJSON{
		IsRunning: resp,
	}
	userJson, _ := json.Marshal(myresp)

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(userJson)
}

func (p *Plugin) handleRecordingReady(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func (p *Plugin) handleGetAttendeesInfo(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	defer r.Body.Close()

	var request AttendeesRequestJSON
	_ = json.Unmarshal(body, &request)
	meetingID := request.MeetingId
	meetingpointer := p.FindMeeting(meetingID)
	if meetingpointer == nil {
		w.WriteHeader(http.StatusOK)
		return
	}

	postid := meetingpointer.PostId
	if postid == "" {
		w.WriteHeader(http.StatusOK)
		return
	}
	post, err := p.API.GetPost(postid)
	if err != nil {
		http.Error(w, err.Error(), err.StatusCode)
		return
	}
	Length, Array := GetAttendees(meetingID, meetingpointer.ModeratorPW_)
	post.Props["user_count"] = Length
	post.Props["attendees"] = strings.Join(Array, ",")

	if _, err := p.API.UpdatePost(post); err != nil {
		http.Error(w, err.Error(), err.StatusCode)
		return
	}
	myresp := AttendeesResponseJSON{
		Num:       Length,
		Attendees: Array,
	}
	userJson, _ := json.Marshal(myresp)

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(userJson)
}

func (p *Plugin) handlePublishRecordings(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	defer r.Body.Close()

	var request *model.PostActionIntegrationRequest
	if err := json.Unmarshal(body, &request); err != nil {
		p.API.LogError("Error occurred unmarshalling publish recording API request payload. Error: " + err.Error())
		http.Error(w, "Error: couldn't unmarshal request payload", http.StatusInternalServerError)
		return
	}

	recordid := request.Context["record_id"].(string)
	publish := request.Context["publish"].(string)
	meetingID := request.Context["meeting_id"].(string)

	meetingpointer := p.FindMeeting(meetingID)
	if meetingpointer == nil {
		p.API.LogError("Error: Cannot find the meeting_id for the recording, MeetingID#" + meetingID)
		http.Error(w, "Error: Cannot find the meeting_id for the recording, MeetingID#"+meetingID, http.StatusForbidden)
		return
	}

	if _, err := bbbAPI.PublishRecordings(recordid, publish); err != nil {
		p.API.LogError(fmt.Sprintf(
			"Error occurred toggling publish recording. Pubish: %s, meeting ID: %s, error: %s",
			publish,
			meetingpointer.MeetingID_,
			err.Error()),
		)
		http.Error(w, "Error: Recording not found", http.StatusForbidden)
		return
	}

	post, appErr := p.API.GetPost(meetingpointer.PostId)
	if appErr != nil {
		p.API.LogError("Error: cannot find the post message for this recording. Error: " + appErr.Error())
		http.Error(w, "Error: cannot find the post message for this recording \n"+appErr.Error(), appErr.StatusCode)
		return
	}

	post.AddProp(propKeyIsPublished, publish)

	originalAttachments := post.Attachments()
	newAttachments := []*model.MessageAttachment{{}, originalAttachments[1]}

	for i := range originalAttachments[0].Fields {
		field := originalAttachments[0].Fields[i]

		if field.Title != notesFieldTitle && field.Title != recordingsFieldTitle {
			newAttachments[0].Fields = append(newAttachments[0].Fields, field)
		}
	}

	if publish == "true" {
		post.Message += " #recording"
		newAttachments[1].Actions[0].Name = "Make Recording Invisible"
		newAttachments[1].Actions[0].Integration.Context["publish"] = "false"

		if recordingURL := post.GetProp(propKeyRecordingURL); recordingURL != nil {
			newAttachments[0].Fields = append(newAttachments[0].Fields, &model.MessageAttachmentField{
				Title: recordingsFieldTitle,
				Value: fmt.Sprintf("[Click to view recordings](%s)", recordingURL),
				Short: false,
			})
		}

		if notesURL := post.GetProp(propKeyNotesURL); notesURL != nil {
			newAttachments[0].Fields = append(newAttachments[0].Fields, &model.MessageAttachmentField{
				Title: notesFieldTitle,
				Value: fmt.Sprintf("[Click to view notes](%s)", notesURL),
				Short: false,
			})
		}
	} else {
		post.Message = strings.ReplaceAll(post.Message, "#recording", "")
		newAttachments[1].Actions[0].Name = "Make Recording Visible"
		newAttachments[1].Actions[0].Integration.Context["publish"] = "true"
	}

	model.ParseMessageAttachment(post, newAttachments)

	if _, err := p.API.UpdatePost(post); err != nil {
		p.API.LogError(
			"Failed to update post after updating recording publish status. Meeting ID: %s, post ID: %s, error: %s",
			meetingpointer.MeetingID_,
			post.Id,
			err.Error(),
		)
		http.Error(w, err.Error(), err.StatusCode)
		return
	}

	// update post props with new recording status
	w.WriteHeader(http.StatusOK)
}

func (p *Plugin) handleDeleteRecordingsConfirmation(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	defer r.Body.Close()

	var request *model.PostActionIntegrationRequest
	if err := json.Unmarshal(body, &request); err != nil {
		p.API.LogError("Error occurred unmarshalling handleDeleteRecordingsConfirmation request body. Error: " + err.Error())
		_, _ = w.Write([]byte("Error occurred unmarshalling handleDeleteRecordingsConfirmation request body"))
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	rawContext, _ := json.Marshal(request.Context)

	dialog := model.OpenDialogRequest{
		TriggerId: request.TriggerId,
		URL:       fmt.Sprintf("%s/plugins/bigbluebutton/deleterecordings", *p.API.GetConfig().ServiceSettings.SiteURL),
		Dialog: model.Dialog{
			CallbackId:       "bbbDeleteRecordingConfirmation",
			Title:            "Confirm recording deletion.",
			IntroductionText: "Once deleted, the recording will be gone forever.\nThis action is irreversible.",
			State:            string(rawContext),
			SubmitLabel:      "Submit",
			Elements: []model.DialogElement{
				{
					DisplayName: "Are you sure?",
					Name:        "sure",
					Type:        "radio",
					Options: []*model.PostActionOptions{
						{
							Text:  "Yes",
							Value: "yes",
						},
						{
							Text:  "No",
							Value: "no",
						},
					},
				},
			},
		},
	}

	if err := p.API.OpenInteractiveDialog(dialog); err != nil {
		p.API.LogError("Error occurred opening delete recording confirmation modal. Error: " + err.Error())
		_, _ = w.Write([]byte("Error occurred opening delete recording confirmation modal"))
		w.WriteHeader(http.StatusInsufficientStorage)
		return
	}

	response := model.PostActionIntegrationResponse{
		Update:           nil,
		EphemeralText:    "",
		SkipSlackParsing: false,
	}

	rawResponse, _ := json.Marshal(response)
	_, _ = w.Write(rawResponse)
	w.WriteHeader(http.StatusOK)
}

func (p *Plugin) handleDeleteRecordings(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	defer r.Body.Close()

	var request *model.SubmitDialogRequest
	_ = json.Unmarshal(body, &request)

	if request.Submission["sure"] != "yes" {
		return
	}

	var state map[string]string
	if err := json.Unmarshal([]byte(request.State), &state); err != nil {
		p.API.LogError("Error occurred unmarshalling delete recording confirmation state. Error: " + err.Error())
		return
	}

	recordID := state["record_id"]
	if _, err := bbbAPI.DeleteRecordings(recordID); err != nil {
		http.Error(w, "Error: Recording not found", http.StatusForbidden)
		return
	}

	meetingID := state["meeting_id"]
	meetingpointer := p.FindMeeting(meetingID)
	if meetingpointer == nil {
		http.Error(w, "Error: Cannot find the meeting_id for the recording", http.StatusForbidden)
		return
	}

	post, appErr := p.API.GetPost(meetingpointer.PostId)
	if appErr != nil {
		http.Error(w, "Error: cannot find the post message for this recording \n"+appErr.Error(), appErr.StatusCode)
		return
	}

	post.AddProp(propKeyIsDeleted, "true")
	post.AddProp(propKeyRecordingStatus, "Recording Deleted")

	post.Message = strings.ReplaceAll(post.Message, "#recording", "")
	attachments := make([]*model.MessageAttachment, 1)
	attachments[0] = &model.MessageAttachment{}

	for _, field := range post.Attachments()[0].Fields {
		if field.Title != notesFieldTitle && field.Title != recordingsFieldTitle {
			attachments[0].Fields = append(attachments[0].Fields, field)
		}
	}

	model.ParseMessageAttachment(post, attachments)

	if _, err := p.API.UpdatePost(post); err != nil {
		http.Error(w, "Error: could not update post \n"+err.Error(), err.StatusCode)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func (p *Plugin) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	config := p.config()

	sanitizedConfig := config.AsMap()

	data, err := json.Marshal(sanitizedConfig)
	if err != nil {
		p.API.LogError("Error occurred marshaling sanitizing config.", "error", err.Error())
		http.Error(w, "Error occurred marshaling sanitizing config", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

func (p *Plugin) handleRedirect(w http.ResponseWriter, r *http.Request) {
	_, _ = fmt.Fprint(w, closeWindowScript)
}

type isRunningResponseJSON struct {
	IsRunning bool `json:"running"`
}
