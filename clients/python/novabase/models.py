"""Typed models returned by the NovaBase client."""
from __future__ import annotations

from typing import Any, Dict, Generic, List, Optional, TypeVar

from pydantic import BaseModel, ConfigDict, Field


class Record(BaseModel):
    """A collection record. Extra fields are kept and readable as attributes or with ``record["name"]``."""

    model_config = ConfigDict(extra="allow")

    id: str
    collectionId: str = ""
    collectionName: str = ""

    def __getitem__(self, key: str) -> Any:
        return getattr(self, key)

    def get(self, key: str, default: Any = None) -> Any:
        return getattr(self, key, default)


class BroadcastMessage(BaseModel):
    id: str
    channel: str
    event: str
    payload: Any
    sender: str = ""
    time: str


class BroadcastHistory(BaseModel):
    messages: List[BroadcastMessage]
    nextCursor: str
    hasMore: bool


class ListResult(BaseModel):
    page: int
    perPage: int
    totalItems: int
    totalPages: int
    items: List[Record]


class AuthResult(BaseModel):
    model_config = ConfigDict(extra="allow")
    token: str
    record: Record


class ScoredItem(BaseModel):
    model_config = ConfigDict(extra="allow")
    item: str
    score: float
    breakdown: Dict[str, float] = Field(default_factory=dict)
    record: Dict[str, Any] = Field(default_factory=dict)


class FeedResult(BaseModel):
    feed: str
    items: List[ScoredItem]
    dropped: Dict[str, int] = Field(default_factory=dict)


class Job(BaseModel):
    model_config = ConfigDict(extra="allow")
    id: str


class Usage(BaseModel):
    model_config = ConfigDict(extra="allow")
    prompt_tokens: int = 0
    completion_tokens: int = 0


class ChatChoice(BaseModel):
    model_config = ConfigDict(extra="allow")
    message: Dict[str, Any] = Field(default_factory=dict)


class ChatResult(BaseModel):
    model_config = ConfigDict(extra="allow")
    choices: List[ChatChoice] = Field(default_factory=list)
    usage: Optional[Usage] = None

    @property
    def text(self) -> str:
        return self.choices[0].message.get("content", "") if self.choices else ""


class RenderedPrompt(BaseModel):
    name: str
    version: int
    text: str


class SearchHit(BaseModel):
    model_config = ConfigDict(extra="allow")


class PresenceUser(BaseModel):
    collection: str
    id: str
    name: str = ""
    connections: int
    since: str


class PresenceRoster(BaseModel):
    online: int
    users: List[PresenceUser]


class FlagEvaluation(BaseModel):
    key: str
    enabled: bool
    version: int


class VectorBucket(BaseModel):
    name: str
    dimensions: int
    metric: str


class VectorBucketHit(BaseModel):
    key: str
    score: float


class PasswordlessChallenge(BaseModel):
    challengeId: str
