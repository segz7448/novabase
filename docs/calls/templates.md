# Call SDK starters and planned layouts

[`starter.mjs`](starter.mjs) contains Business Meeting and Personal Call DOM starters for an existing signed-in app. Import `mountBusinessMeeting(root, { calls, room })` or `mountPersonalCall(root, { calls, me, callee })`. `me` and `callee` are authorized `authCollectionId:recordId` values. Pass a `NovaBaseCalls` instance configured with your app's ordinary account token. The returned async cleanup function detaches the UI and stops media. Use the module as source, not as a native incoming-call claim. The illustrations below are design references: effects, host recording, waiting rooms, chat and polls are not implemented by these starters.

## Business Meeting

Open a room, check your devices, then join the meeting. The Business Meeting template puts the meeting stage at the center and keeps meeting controls along the bottom.

### Meeting room

![Business Meeting template design. Header with title, participant count and timer. Large camera-off tile with a blue avatar. The thirteen bottom controls are listed in the table below.](images/business-meeting.jpg)

| Position | Controls as shown, left to right |
|---|---|
| Header | **Meeting** is centered. Participant count and elapsed time are top right. |
| Stage | The participant tile fills most of the screen. A camera-off avatar is centered and a mic state appears beside the name at bottom left. More participants can be shown as a gallery. |
| Bottom left | **Full Screen** expands the call; **Share Screen** opens the browser chooser; **Record** represents planned recording, not a current capability; **Share PIP** represents a compact share preview where supported. |
| Bottom center | **Mic Off** and **Video Off** show the current state and toggle the participant's devices. **Mute All** is a planned host control. **Settings** opens device settings; **Leave** disconnects that participant. |
| Bottom right | **Chat**, **Polls**, **Participants** and **Plugins** open their matching panel or picker. The current SDK provides a roster, not these built-in panels or collaboration features. |

### Screen sharing and chat

![Business Meeting screen sharing template design. Large share preview at left with Stop Sharing and Expand Preview. Small self tile above the Everyone chat panel on the right. The lower toolbar reads Stop Sharing, Mic Off, Video Off, Leave, Settings.](images/business-screen-share.jpg)

- **Main stage:** **Stop Sharing** ends the share. **Expand Preview** enlarges the preview without ending the share. For the presenter, the layout shows a status in the main preview; other participants see the shared content.
- **Right panel:** The small self tile sits above chat. **Everyone** selects the conversation. The message composer has an attachment icon, a person icon, a sticker icon and a blue send button. The existing Calls SDK does not provide in-meeting chat.
- **Bottom bar, left to right:** **Stop Sharing**, **Mic Off**, **Video Off**, **Leave**, **Settings**.

Sharing **replaces the presenter's outgoing camera video**, rather than sending two video feeds. NovaBase's existing SDK tries to restore the previous camera track when sharing ends if that track is still live. Other participants can keep their own cameras on.

Private rooms, roster, media and screen-share track replacement are available now. Pre-join UI, waiting-room admission, meeting roles and the other illustrated controls are part of the template design and are not in the current SDK. A room allowlist is not a waiting room or a host role. Calls do not record media today.

## Personal Call

Call a person or a group, see who is calling, and reach the controls with your thumb. The system incoming screen, camera flip, audio routing and minimize behavior depend on the device and app.

### One-to-one voice and video

![Personal Call template designs side by side. Voice on the left has a centered portrait and five bottom controls. Video on the right fills the phone, with self-view and camera controls overlaid.](images/personal-one-to-one.jpg)

- **Voice, left:** A contact portrait is centered. **Minimize** is at top left and **Add participant** at top right. The bottom row runs **More**, **Video**, **Speaker**, **Mute**, **End**. **Video** starts an opt-in move to video, and does not turn on the other person's camera.
- **Video, right:** The other person fills the display. **Minimize** and **Add participant** stay in the top corners. A small self-view sits at lower right, with camera swap and an effects control alongside it. The visible bottom controls are **Audio route**, **Mute** and **End**. The other phone partly covers the left edge of this toolbar in the illustration.
- **More** is where **Share screen** goes when supported. Sharing takes the place of camera video; microphone audio is separate. Minimizing should preserve the call. Use picture-in-picture only where supported.

### Group voice

![Personal Call group voice template design. Nine avatar tiles with a blue outline around the active speaker. Minimize and Participants sit at the top. More, Video, Speaker, Mute and End run along the bottom.](images/personal-group-voice.jpg)

The group layout uses a grid of avatars for voice, or video and avatar tiles for video. The shown voice view labels participants, outlines the active speaker and marks muted participants. **Minimize** is top left and **Participants** top right. The bottom row is **More**, **Video**, **Speaker**, **Mute** and **End**. Ending a group call normally leaves the call for that participant; those still connected can continue.

### Incoming call

*Incoming-call image pending.* The planned screen shows who is calling and whether it is voice or video. It lets the recipient answer or decline, start muted, or answer a video invitation without sharing the camera. Selecting a preference does not answer the call or give anyone access to the mic or camera. The foreground starter handles authenticated invite updates. It does not implement an OS lock-screen incoming call.

### Call states and delivery

- **Calling:** the server has accepted the invitation. **Ringing:** a receiving client has acknowledged presenting the incoming call. Submitting a Web Push notification is not a ringing receipt.
- **Connecting:** an answer won on an eligible device; the SDK is setting up media. **Connected:** call media is ready. **Reconnecting:** media was interrupted and the client is trying to recover. Dismiss stale offers when the caller cancels, the invitation expires, or another device answers.
- **Ended:** show whether the call ended normally, was declined, expired or never connected. Personal history is available to participants; persistent group rooms have explicit membership.

Both starters can build on the current room engine. Personal Call needs an explicitly permitted auth collection. The SDK supports expiry, cancellation and one accepted answer across eligible devices. Use the [ringing and notifications guidance](../calls.md#ringing-and-notifications) to distinguish in-app ringing, push notices and native incoming calls.

## Shared media roadmap

Today each publisher has one outgoing video slot, and the browser SDK subscribes to all other publishers. The planned group-call improvements are active-speaker cues, sending each viewer the video they need, and selecting video quality based on network conditions. These are separate from the layout. Neither starter adds a parallel camera stream while presenting.

Both starters use the same media encryption policy. Today each participant's connection to the host is encrypted, and the SFU is trusted. Optional end-to-end media encryption is planned as a setting the NovaBase host may turn on or leave off. Do not advertise it for a deployment until that feature exists and is enabled.
