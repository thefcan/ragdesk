"""Unit tests for prompt building and the fake chat provider (no deps)."""

from app.chat import FakeChat, build_prompt


def test_build_prompt_includes_context_and_question():
    sources = [{"document_id": "d1", "title": "Handbook", "content": "Remote-first policy."}]
    prompt = build_prompt(sources, "What is the policy?")
    assert "Handbook" in prompt
    assert "Remote-first policy." in prompt
    assert "What is the policy?" in prompt


def test_build_prompt_handles_no_sources():
    prompt = build_prompt([], "anything?")
    assert "no relevant documents" in prompt


def test_build_prompt_includes_conversation_history():
    sources = [{"document_id": "d1", "title": "Handbook", "content": "Free plan: 25 docs."}]
    history = [
        {"role": "user", "content": "How many docs on Free?"},
        {"role": "assistant", "content": "The Free plan allows 25 documents."},
    ]
    prompt = build_prompt(sources, "And on Pro?", history)
    assert "Conversation so far:" in prompt
    assert "User: How many docs on Free?" in prompt
    assert "Assistant: The Free plan allows 25 documents." in prompt
    # The current question still comes last.
    assert prompt.rstrip().endswith("Question: And on Pro?\nAnswer:")


def test_build_prompt_omits_history_section_when_empty():
    prompt = build_prompt([], "hi", [])
    assert "Conversation so far:" not in prompt


def test_build_prompt_caps_history_turns():
    long_history = [{"role": "user", "content": f"msg{i}"} for i in range(20)]
    prompt = build_prompt([], "now?", long_history)
    # Only the most recent MAX_HISTORY_TURNS are folded in.
    assert "msg19" in prompt
    assert "msg0" not in prompt


def test_fake_chat_streams_tokens():
    tokens = list(FakeChat().stream("prompt"))
    assert len(tokens) > 1
    assert "".join(tokens).strip().endswith("answer.")


class _Boom:
    """Provider that dies before producing anything."""

    def stream(self, prompt):
        raise RuntimeError("quota exceeded")
        yield  # pragma: no cover - makes this a generator


class _Empty:
    """Provider that completes without a single token (safety-empty)."""

    def stream(self, prompt):
        return iter(())


class _MidStreamBoom:
    """Provider that fails after tokens have already flowed."""

    def stream(self, prompt):
        yield "partial "
        raise RuntimeError("connection reset")


def test_fallback_used_when_primary_errors_before_tokens():
    from app.chat import FakeChat, FallbackChat

    chain = FallbackChat(_Boom(), FakeChat())
    out = "".join(chain.stream("q"))
    assert "answer" in out  # FakeChat's canned reply arrived


def test_fallback_used_when_primary_produces_nothing():
    from app.chat import FakeChat, FallbackChat

    chain = FallbackChat(_Empty(), FakeChat())
    out = "".join(chain.stream("q"))
    assert "answer" in out


def test_fallback_never_stitches_after_tokens_flowed():
    import pytest

    from app.chat import FakeChat, FallbackChat

    chain = FallbackChat(_MidStreamBoom(), FakeChat())
    gen = chain.stream("q")
    assert next(gen) == "partial "
    with pytest.raises(RuntimeError):
        list(gen)


def test_get_chat_provider_builds_fallback_chain():
    from app.chat import FallbackChat, get_chat_provider
    from app.config import settings

    old_primary, old_fb = settings.chat_provider, settings.chat_fallback_provider
    try:
        settings.chat_provider = "fake"
        settings.chat_fallback_provider = "groq"
        assert isinstance(get_chat_provider(), FallbackChat)
        # Same provider twice degrades to just the primary.
        settings.chat_fallback_provider = "fake"
        assert not isinstance(get_chat_provider(), FallbackChat)
    finally:
        settings.chat_provider, settings.chat_fallback_provider = old_primary, old_fb


def test_chat_stream_reports_empty_answer(monkeypatch):
    from fastapi.testclient import TestClient

    import app.main as main_mod
    from app.config import settings

    monkeypatch.setattr(main_mod, "retrieve", lambda *a, **k: [])
    monkeypatch.setattr(main_mod, "get_chat_provider", lambda: _Empty())
    old = settings.internal_token
    settings.internal_token = ""
    try:
        client = TestClient(main_mod.app)
        resp = client.post("/chat", json={"workspace_id": "w", "question": "q"})
        assert resp.status_code == 200
        lines = [line for line in resp.text.split("\n") if line.strip()]
        assert any('"error"' in line and "rewording" in line for line in lines)
        assert lines[-1] == '{"type": "done"}'
    finally:
        settings.internal_token = old
