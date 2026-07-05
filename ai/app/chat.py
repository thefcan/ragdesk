"""Provider-agnostic chat: a streaming Ollama client and a deterministic fake."""

import json
import logging
from abc import ABC, abstractmethod
from collections.abc import Iterator

import httpx

from app.config import settings

logger = logging.getLogger("ragdesk-ai")


class ChatProvider(ABC):
    @abstractmethod
    def stream(self, prompt: str) -> Iterator[str]: ...


class OllamaChat(ChatProvider):
    """Streams tokens from a local Ollama generation model (free, $0)."""

    def stream(self, prompt: str) -> Iterator[str]:
        with httpx.Client(base_url=settings.ollama_base_url, timeout=120.0) as client:
            with client.stream(
                "POST",
                "/api/generate",
                json={"model": settings.chat_model, "prompt": prompt, "stream": True},
            ) as resp:
                resp.raise_for_status()
                for line in resp.iter_lines():
                    if not line:
                        continue
                    obj = json.loads(line)
                    token = obj.get("response")
                    if token:
                        yield token
                    if obj.get("done"):
                        break


class GeminiChat(ChatProvider):
    """Streams tokens from Google's Gemini chat API (free tier) over SSE."""

    def stream(self, prompt: str) -> Iterator[str]:
        model = settings.gemini_chat_model
        payload = {"contents": [{"parts": [{"text": prompt}]}]}
        with httpx.Client(base_url=settings.gemini_base_url, timeout=120.0) as client:
            with client.stream(
                "POST",
                f"/models/{model}:streamGenerateContent",
                params={"key": settings.gemini_api_key, "alt": "sse"},
                json=payload,
            ) as resp:
                resp.raise_for_status()
                for line in resp.iter_lines():
                    if not line.startswith("data:"):
                        continue
                    obj = json.loads(line[len("data:") :].strip())
                    for candidate in obj.get("candidates", []):
                        reason = candidate.get("finishReason")
                        if reason and reason != "STOP":
                            # Surfaced in logs so empty answers are diagnosable
                            # (SAFETY/RECITATION completions carry no parts).
                            logger.warning("gemini finished with reason %s", reason)
                        for part in candidate.get("content", {}).get("parts", []):
                            token = part.get("text")
                            if token:
                                yield token


class GroqChat(ChatProvider):
    """Streams tokens from Groq's OpenAI-compatible chat API (free tier)."""

    def stream(self, prompt: str) -> Iterator[str]:
        payload = {
            "model": settings.groq_chat_model,
            "messages": [{"role": "user", "content": prompt}],
            "stream": True,
        }
        headers = {"Authorization": f"Bearer {settings.groq_api_key}"}
        with httpx.Client(base_url=settings.groq_base_url, timeout=120.0) as client:
            with client.stream("POST", "/chat/completions", headers=headers, json=payload) as resp:
                resp.raise_for_status()
                for line in resp.iter_lines():
                    if not line.startswith("data:"):
                        continue
                    data = line[len("data:") :].strip()
                    if data == "[DONE]":
                        break
                    obj = json.loads(data)
                    for choice in obj.get("choices", []):
                        token = choice.get("delta", {}).get("content")
                        if token:
                            yield token


class FakeChat(ChatProvider):
    """Deterministic answer so tests/CI need no model server."""

    def stream(self, prompt: str) -> Iterator[str]:
        yield from ["Based ", "on ", "the ", "context, ", "here ", "is ", "the ", "answer."]


class FallbackChat(ChatProvider):
    """Tries the primary provider, then the fallback when it is safe to.

    The switch only happens while the answer is still empty: a primary that
    errors before its first token, or finishes without producing any (e.g. a
    free-tier 429 or a safety-empty completion), is retried on the fallback.
    Once tokens have flowed, errors propagate — two models must never be
    stitched into one answer.
    """

    def __init__(self, primary: ChatProvider, fallback: ChatProvider) -> None:
        self.primary = primary
        self.fallback = fallback

    def stream(self, prompt: str) -> Iterator[str]:
        produced = False
        try:
            for token in self.primary.stream(prompt):
                produced = True
                yield token
        except Exception as exc:
            if produced:
                raise
            logger.warning("primary chat provider failed before any token: %s", exc)
        if produced:
            return
        logger.info("falling back to secondary chat provider")
        yield from self.fallback.stream(prompt)


def _provider_by_name(name: str) -> ChatProvider:
    if name == "fake":
        return FakeChat()
    if name == "gemini":
        return GeminiChat()
    if name == "groq":
        return GroqChat()
    return OllamaChat()


def get_chat_provider() -> ChatProvider:
    primary = _provider_by_name(settings.chat_provider)
    fb = settings.chat_fallback_provider
    if fb and fb != settings.chat_provider:
        return FallbackChat(primary, _provider_by_name(fb))
    return primary


# Cap how much prior conversation is folded into the prompt, so follow-up
# context can never blow up prompt size or cost (the API layer also bounds it).
MAX_HISTORY_TURNS = 8


def build_prompt(sources: list[dict], question: str, history: list[dict] | None = None) -> str:
    if not sources:
        context = "(no relevant documents found)"
    else:
        context = "\n\n".join(
            f"[{i + 1}] {s['title']}:\n{s['content']}" for i, s in enumerate(sources)
        )

    conversation = ""
    if history:
        turns = []
        for turn in history[-MAX_HISTORY_TURNS:]:
            speaker = "User" if turn.get("role") == "user" else "Assistant"
            turns.append(f"{speaker}: {turn.get('content', '')}")
        conversation = "Conversation so far:\n" + "\n".join(turns) + "\n\n"

    return (
        "You are ragdesk, an assistant that answers questions about the user's own documents. "
        "Use the context below to answer as fully and helpfully as you can: you may summarise, "
        "analyse, compare, evaluate and draw reasonable conclusions from it — for example "
        "reviewing or scoring a document the user asks about. Ground factual claims about the "
        "documents in the context and cite the sources you use by their bracketed number, like "
        "[1]. You can also use the conversation so far to answer follow-up questions and to "
        "recall what was said earlier in the chat — for example when the user refers back to a "
        "previous question or answer. Say you don't have enough information only when the answer "
        "is in neither the documents nor the conversation, and then briefly say what is missing."
        f"\n\nContext:\n{context}\n\n{conversation}Question: {question}\nAnswer:"
    )
