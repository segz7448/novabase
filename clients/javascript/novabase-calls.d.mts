export interface CallParticipant {
    id: string;
    name: string;
    publication?: string;
    audio: boolean;
    video: boolean;
    audioOnly?: boolean;
    videoLayered?: boolean;
}
export interface CallRoom { id: string; name: string; requireE2EE?: boolean }
export interface CallScopedMediaKeys {
    send: { audio: Uint8Array; video: Uint8Array };
    receive: { audio: Uint8Array; video: Uint8Array };
}
export type CallMediaEncryption =
    | { mode: "inactive" | "dtls-srtp" | "e2ee-pending" | "e2ee-unavailable"; endToEnd: false }
    | { mode: "sframe"; endToEnd: true };
export interface CallOptions {
    baseURL?: string;
    token: string | (() => string | Promise<string>);
    pollMs?: number;
    relayOnly?: boolean;
    deviceKey?: string;
    scalableVideo?: boolean;
    requireEndToEndEncryption?: boolean;
    e2eeKeyProvider?: (input: { room: string; signal: AbortSignal }) => Promise<CallScopedMediaKeys>;
    videoQuality?: "full" | "base" | "audio" | "auto";
    turnTransport?: "udp" | "tcp" | "tls";
}
export type CallRoute = "sfu" | "turn";
export interface CallMediaState {
    state: "idle" | "waiting" | "flowing" | "reconnecting";
    inboundRTP: boolean;
    outboundRTP: boolean;
    sfuConfirmed: boolean;
    publishRoute: CallRoute | null;
    subscribeRoutes: CallRoute[];
    participantsReceiving: number;
}
export interface PersonalCall {
    id: string;
    caller: string;
    callee: string;
    mode: "voice" | "video";
    state: "pending" | "ringing" | "answered" | "ended";
    reason?: "busy" | "declined" | "canceled" | "expired" | "no_answer" | "hangup" | "duration_limit";
    createdAt: number;
    deadline: number;
    ringingAt?: number;
    answeredAt?: number;
    endedAt?: number;
    room?: string;
}
export interface CallEvents {
    incomingquality: CustomEvent<{id:string;quality:"full"|"base"|"audio"}>;
    scalablevideo: CustomEvent<{configured: boolean; mode?: "L1T2"}>;
    mediapolicy: CustomEvent<{audioOnly: boolean}>;
    personalcalls: CustomEvent<PersonalCall[]>;
    sessionreplaced: CustomEvent<{id: string}>;
    speaker: CustomEvent<{id: string | null}>;
    quality: CustomEvent<{bitrate: number; loss: number; jitterMs: number; jitterBufferMs: number | null; audioConcealed:number; activity:"unknown"|"quiet"|"activity"; levels: {id: string; level: number}[]}>;
    videoquality: CustomEvent<{active: boolean; bitrate: number}>;
    mediastate: CustomEvent<CallMediaState>;
    mediaencryption: CustomEvent<CallMediaEncryption>;
    roster: CustomEvent<CallParticipant[]>;
    track: CustomEvent<{ id: string; participant: CallParticipant; track: MediaStreamTrack; stream: MediaStream }>;
    streamexit: CustomEvent<{ id: string }>;
    error: CustomEvent<unknown>;
    disconnected: CustomEvent<CallError>;
}
export type CallIncomingQuality = "full" | "base" | "audio";
export interface CallQualityState { quality:CallIncomingQuality; pressure:number; healthy:number; changedAt:number }
export function videoQualityDecision(previous:CallQualityState|undefined, sample: {loss:number;jitterMs:number;packets:number;audio:boolean;layered:boolean}, now:number): CallQualityState;
export class CallError extends Error { status: number; reason?: string; constructor(message: string, status?: number, reason?: string) }
export class NovaBaseCalls extends EventTarget {
    constructor(options: CallOptions);
    get id(): string | null;
    get participants(): CallParticipant[];
    get mediaEncryption(): CallMediaEncryption;
    get mediaState(): CallMediaState;
    get localStream(): MediaStream;
    listRooms(): Promise<CallRoom[]>;
    invite(callee: string, options?: {mode?: "voice" | "video"}): Promise<PersonalCall>;
    listPersonalCalls(options?: {history?: boolean}): Promise<PersonalCall[]>;
    callAction(id: string, action: "ring" | "answer" | "decline" | "cancel" | "end"): Promise<PersonalCall>;
    watchPersonalCalls(signal: AbortSignal): Promise<void>;
    join(room: string, options?: { stream?: MediaStream }): Promise<string>;
    capture(constraints?: MediaStreamConstraints): Promise<MediaStream>;
    shareDisplay(constraints?: DisplayMediaStreamOptions): Promise<MediaStream>;
    stopDisplayShare(): Promise<boolean>;
    switchCamera(facingMode: "user" | "environment"): Promise<MediaStreamTrack>;
    setAudioOutput(mediaElement: HTMLMediaElement, deviceId?: string): Promise<void>;
    pictureInPicture(video: HTMLVideoElement): Promise<boolean>;
    publish(stream: MediaStream): Promise<void>;
    replaceTrack(kind: "audio" | "video", track: MediaStreamTrack | null): Promise<void>;
    setVideoQuality(quality: "full" | "base" | "audio" | "auto", participantId?: string): void;
    setMuted(kind: "audio" | "video", muted: boolean): void;
    unpublish(): Promise<void>;
    reconnect(): Promise<boolean>;
    stats(): Promise<{ publish: RTCStatsReport | null; subscribe: Map<string, RTCStatsReport> }>;
    leave(options?: { stopTracks?: boolean }): Promise<void>;
    addEventListener<K extends keyof CallEvents>(type: K, callback: (event: CallEvents[K]) => void, options?: boolean | AddEventListenerOptions): void;
    addEventListener(type: string, callback: EventListenerOrEventListenerObject | null, options?: boolean | AddEventListenerOptions): void;
}
