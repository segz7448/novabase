export interface CallParticipant {
    id: string;
    name: string;
    publication?: string;
    audio: boolean;
    video: boolean;
}
export interface CallRoom { id: string; name: string }
export interface CallOptions {
    baseURL?: string;
    token: string | (() => string | Promise<string>);
    pollMs?: number;
    relayOnly?: boolean;
    turnTransport?: "udp" | "tcp" | "tls";
}
export interface CallEvents {
    roster: CustomEvent<CallParticipant[]>;
    track: CustomEvent<{ id: string; participant: CallParticipant; track: MediaStreamTrack; stream: MediaStream }>;
    streamexit: CustomEvent<{ id: string }>;
    error: CustomEvent<unknown>;
    disconnected: CustomEvent<CallError>;
}
export class CallError extends Error { status: number; constructor(message: string, status?: number) }
export class NovaBaseCalls extends EventTarget {
    constructor(options: CallOptions);
    get id(): string | null;
    get participants(): CallParticipant[];
    get localStream(): MediaStream;
    listRooms(): Promise<CallRoom[]>;
    join(room: string, options?: { stream?: MediaStream }): Promise<string>;
    capture(constraints?: MediaStreamConstraints): Promise<MediaStream>;
    shareDisplay(constraints?: DisplayMediaStreamOptions): Promise<MediaStream>;
    publish(stream: MediaStream): Promise<void>;
    replaceTrack(kind: "audio" | "video", track: MediaStreamTrack | null): Promise<void>;
    setMuted(kind: "audio" | "video", muted: boolean): void;
    unpublish(): Promise<void>;
    stats(): Promise<{ publish: RTCStatsReport | null; subscribe: Map<string, RTCStatsReport> }>;
    leave(options?: { stopTracks?: boolean }): Promise<void>;
    addEventListener<K extends keyof CallEvents>(type: K, callback: (event: CallEvents[K]) => void, options?: boolean | AddEventListenerOptions): void;
    addEventListener(type: string, callback: EventListenerOrEventListenerObject | null, options?: boolean | AddEventListenerOptions): void;
}
