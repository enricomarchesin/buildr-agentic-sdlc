"""H2 must ask Claude what Claude Code asks it, as H1 did, because the model thinks without limit if it is not told
otherwise; and every other builder the same: reasoning at medium effort, the same output limit."""

from __future__ import annotations

import pytest

import models
from models import (
    BETAS,
    CLAUDE_SETTINGS as SETTINGS,
    CONTEXT_WINDOWS,
    FAMILIES,
    LOCAL_MODELS,
    LOCAL_SETTINGS,
    OTHER_SETTINGS,
    SUMMARY_MODELS,
    settings_for,
)


def test_the_output_limit_is_claude_codes():
    assert SETTINGS['max_tokens'] == 128_000


def test_thinking_is_adaptive_with_its_text_left_out():
    assert SETTINGS['extra_body'] == {'thinking': {'type': 'adaptive', 'display': 'omitted'}}


def test_effort_is_medium():
    assert SETTINGS['anthropic_effort'] == 'medium'


def test_the_betas_that_change_the_models_behaviour_are_declared():
    assert set(BETAS.split(',')) == {'interleaved-thinking-2025-05-14', 'effort-2025-11-24'}


def test_claude_gets_claude_codes_settings_and_the_others_reasoning_at_medium():
    assert settings_for('claude-sonnet-5-5') is SETTINGS
    for model in FAMILIES:
        local = model in LOCAL_MODELS or model in SUMMARY_MODELS.values()
        expected = (models.LOCAL_XHIGH_SETTINGS if model in models.LOCAL_XHIGH else models.LOCAL_64K_SETTINGS if model in models.LOCAL_64K
                    else models.LOCAL_64K_SERVER_EFFORT_SETTINGS if model in models.LOCAL_64K_SERVER_EFFORT
                    else models.LOCAL_64K_MEDIUM_SETTINGS if model in models.LOCAL_64K_MEDIUM
                    else models.LOCAL_EFFORT_SETTINGS if model in models.LOCAL_EFFORT else LOCAL_SETTINGS if local
                    else models.HIGH_EFFORT_SETTINGS if model in models.HIGH_EFFORT
                    else models.ONE_CALL_SETTINGS if model == 'gpt-6-luna' else OTHER_SETTINGS)
        if model in models.NEMOCHONK:
            assert settings_for(model) == {**expected, 'extra_body': {'min_p': 0.005}}
            continue
        assert settings_for(model) is expected
    assert OTHER_SETTINGS == {'max_tokens': 128_000, 'openai_reasoning_effort': 'medium'}
    # the cloud models that refuse or lack `medium` are asked for `high`, their default, within the same limit
    assert models.HIGH_EFFORT_SETTINGS == {'max_tokens': 128_000, 'openai_reasoning_effort': 'high'}
    assert set(models.HIGH_EFFORT) == {'subq-savant-1.4', 'mistral-5-flash', 'mistral-5-nano'}
    assert not set(models.HIGH_EFFORT) & set(LOCAL_MODELS)


def test_the_local_models_get_an_output_limit_and_no_reasoning_effort():
    # halogen caps max_tokens at 65,536 and defaults to 8,192 when none is sent; the proxy refuses reasoning_effort for it
    assert LOCAL_SETTINGS == {'max_tokens': 32_768}
    assert set(LOCAL_MODELS) == {'Qwen3.8-27B-ISTA-f16kv:thinking-medium', 'halogen-qwen3.8-flash-next', 'ds4-deepseek-v4-flash',
                                 'Qwen3.6-35B-A3B:coding', 'unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_M',
                                 's256/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF:IQ3_S', 's256/unsloth/Inkling-2-Mini-GGUF:UD-Q4_K_M', 's256/unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_M', 's256/ISTA-DASLab/Qwen3.8-27B-GSQ-RCO-GGUF:IQ3_S', 's256/strata/hy4-flash-sq-128', 's256/strata/unsloth-ud-q6_k_xl',
                                 's256/strata/Qwen3.8-Flash-Next IQ3_S',
                                 's256/splash/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF:IQ3_S',
                                 's256/splash/unsloth/Ornith-1.5-122B-GGUF:UD-Q4_K_XL', 's256/splash/qwen4-35b-a3b',
                                 's256/strata/hy4-flash', 's256/strata/qwen3.8-flash-next-q6', 's256/splash/qwen3.8-27b',
                                 's256/sushi/deepseek-v4.1-flash', 's256/sushi/hy4-flash', 's256/sushi/deepseek-v4.1-flash-loop',
                                 's256/sushi/nemochonk-flash-422b-a24b', 's256/omlx/nemochonk-flash', 's256/omlx/muse-glimmer-1.5-30b',
                                 's256/sushi/nemochonk-flash'}
    # only the local models without an alias or a list of their own get no effort at all
    for model in LOCAL_MODELS:
        if settings_for(model) is LOCAL_SETTINGS:
            assert 'openai_reasoning_effort' not in settings_for(model)


def test_a_local_model_with_no_effort_alias_asks_for_medium_within_the_local_limit():
    assert models.LOCAL_EFFORT_SETTINGS == {'max_tokens': 32_768, 'openai_reasoning_effort': 'medium'}
    assert set(models.LOCAL_EFFORT) <= set(LOCAL_MODELS)
    assert models.LOCAL_XHIGH_SETTINGS == {'max_tokens': 65_536, 'openai_reasoning_effort': 'xhigh'}
    assert set(models.LOCAL_XHIGH) <= set(LOCAL_MODELS)
    assert models.LOCAL_64K_SETTINGS == {'max_tokens': 65_536, 'openai_reasoning_effort': 'high'}
    assert set(models.LOCAL_64K) <= set(LOCAL_MODELS)
    assert models.LOCAL_64K_SERVER_EFFORT_SETTINGS == {'max_tokens': 65_536}
    assert set(models.LOCAL_64K_SERVER_EFFORT) <= set(LOCAL_MODELS)


def test_a_model_h3_does_not_know_is_refused():
    with pytest.raises(ValueError, match='not one of the builders'):
        settings_for('gpt-6.1-sol')


DEEPSEEK_PROFILE = ('ds4-deepseek-v4-flash', 's256/sushi/deepseek-v4.1-flash', 's256/sushi/deepseek-v4.1-flash-loop')
TWO_SYSTEM_MESSAGES = ('s256/strata/hy4-flash-sq-128', 's256/strata/hy4-flash', 's256/sushi/hy4-flash',
                       's256/sushi/nemochonk-flash-422b-a24b', 's256/omlx/nemochonk-flash', 's256/sushi/nemochonk-flash',
                       's256/omlx/muse-glimmer-1.5-30b')


def test_each_builder_is_reached_in_its_own_format(monkeypatch):
    from pydantic_ai.models.anthropic import AnthropicModel
    from pydantic_ai.models.openai import OpenAIChatModel

    import models

    monkeypatch.setenv('HEATCTL_MODEL_URL', 'http://proxy.invalid:4000')
    monkeypatch.setattr(models, 'read_key', lambda: 'test-key')
    claude = models.build_model(run='r', session='s', model='claude-sonnet-5-5')
    assert isinstance(claude, AnthropicModel)
    deepseek = models.build_model(run='r', session='s', model='deepseek-v4.1-flash-1017')
    assert isinstance(deepseek, OpenAIChatModel)
    assert str(deepseek.client.base_url) == 'http://proxy.invalid:4000/v1/'
    assert deepseek.client.default_headers['x-litellm-tags'] == 'heatctl,harness=H4,run=r,session=s'
    # DeepSeek's profile sends its reasoning back in the field DeepSeek's API asks for
    assert deepseek.profile.get('openai_chat_thinking_field') == 'reasoning_content'
    assert deepseek.profile.get('openai_chat_send_back_thinking_parts') == 'field'
    assert deepseek.profile.get('supports_thinking') is True
    # the two Mistral 5 models from the cloud, with the window the proxy lists for both
    for model in ('mistral-5-flash', 'mistral-5-nano'):
        assert models.build_model(run='r', session='s', model=model).profile.get('context_window') == 1_048_576
    glm = models.build_model(run='r', session='s', model='glm-5.3')
    assert glm.profile.get('openai_chat_thinking_field') == 'reasoning_content'
    for model in FAMILIES:
        assert isinstance(models.build_model(run='r', session='s', model=model), OpenAIChatModel)
    # the local models are reached through the proxy's OpenAI format, thinking read from either field it uses
    for model in LOCAL_MODELS:
        local = models.build_model(run='r', session='s', model=model)
        assert str(local.client.base_url) == 'http://proxy.invalid:4000/v1/'
        assert local.profile.get('context_window') == CONTEXT_WINDOWS[model]
        if model in DEEPSEEK_PROFILE:
            # the local DeepSeeks: the cloud DeepSeek's profile, their reasoning sent back in the field DeepSeek asks for
            assert local.profile.get('openai_chat_send_back_thinking_parts') == 'field'
            assert local.profile.get('openai_chat_thinking_field') == 'reasoning_content'
            continue
        if model in TWO_SYSTEM_MESSAGES:
            # Hunyuan, Nemochonk and Muse Glimmer: not the Qwen profile; their servers take two leading system messages
            assert local.profile.get('openai_chat_supports_multiple_system_messages', True) is True
            continue
        assert local.profile.get('openai_chat_send_back_thinking_parts', 'auto') == 'auto'
        # the loop's two leading system messages go out as one: the Qwen template accepts a system message only first
        assert local.profile.get('openai_chat_supports_multiple_system_messages') is False


def test_the_mistral_cloud_models_send_their_thinking_back_in_reasoning_content(monkeypatch):
    """The cloud gives a reply's thinking in `reasoning` at times and drops that field when it is sent back; read from either
    field, it goes back in `reasoning_content`, in the request as the framework maps it."""
    import asyncio

    from pydantic_ai.messages import ModelRequest, ModelResponse, TextPart, ThinkingPart, UserPromptPart
    from pydantic_ai.models import ModelRequestParameters

    import models

    monkeypatch.setenv('HEATCTL_MODEL_URL', 'http://proxy.invalid:4000')
    monkeypatch.setattr(models, 'read_key', lambda: 'test-key')
    for model in ('mistral-5-flash', 'mistral-5-nano'):
        built = models.build_model(run='r', session='s', model=model)
        said = [ModelRequest(parts=[UserPromptPart(content='go')])]
        for thought, field in (('came in reasoning', 'reasoning'), ('came in reasoning_content', 'reasoning_content')):
            said += [ModelResponse(parts=[ThinkingPart(content=thought, id=field, provider_name=built.system), TextPart(content='said')],
                                   provider_name=built.system),
                     ModelRequest(parts=[UserPromptPart(content='on')])]
        sent = asyncio.run(built._map_messages(said, ModelRequestParameters(), model_settings={}))
        replies = [message for message in sent if message['role'] == 'assistant']
        assert [reply.get('reasoning_content') for reply in replies] == ['came in reasoning', 'came in reasoning_content']
        assert not any('reasoning' in reply for reply in replies)
    # every other model keeps the framework's default, its thinking back in the field it came in
    assert models.build_model(run='r', session='s', model='s256/sushi/nemochonk-flash').profile.get('openai_chat_send_back_thinking_parts', 'auto') == 'auto'


def test_without_a_setting_the_coder_has_the_frameworks_own_instructions(monkeypatch):
    from agent import instructions_source, make_coder
    from pydantic_ai_harness.coder._instructions import coder_instructions

    monkeypatch.delenv('HEATCTL_INSTRUCTIONS_FILE', raising=False)
    assert instructions_source() == {'source': 'framework default'}
    assert 'Leave only the requested change' in coder_instructions(repo_context=True, delegate_tool=None)
    make_coder()  # builds, and leaves the framework's function in place
    from pydantic_ai_harness.coder import _capability

    assert _capability.coder_instructions is coder_instructions


def test_a_file_replaces_the_instructions_and_is_named_in_the_record(monkeypatch, tmp_path):
    from agent import instructions_source, make_coder
    from pydantic_ai_harness.coder import _capability
    from pydantic_ai_harness.coder._instructions import coder_instructions

    file = tmp_path / 'other.txt'
    file.write_text('Do the task.')
    monkeypatch.setenv('HEATCTL_INSTRUCTIONS_FILE', str(file))
    record = instructions_source()
    assert record['source'] == 'other.txt' and len(record['sha256']) == 64
    make_coder()
    assert _capability.coder_instructions is coder_instructions, 'the framework function is put back after the coder is made'


def test_luna_is_asked_for_one_tool_call_at_a_time():
    # streamed, its parallel calls arrive with empty arguments through the proxy
    assert models.settings_for('gpt-6-luna')['parallel_tool_calls'] is False
    assert 'parallel_tool_calls' not in models.settings_for('glm-5.3')


def test_a_thinking_budget_is_asked_on_every_request_when_set(monkeypatch):
    model = 's256/strata/hy4-flash-sq-128'
    monkeypatch.delenv(models.THINKING_BUDGET_SETTING, raising=False)
    assert 'extra_body' not in settings_for(model)
    monkeypatch.setenv(models.THINKING_BUDGET_SETTING, '16384')
    assert settings_for(model)['extra_body'] == {'thinking_token_budget': 16384}
    assert settings_for(model)['max_tokens'] == 65_536
    assert 'thinking_token_budget' not in settings_for('claude-sonnet-5-5')['extra_body']


def test_nemochonk_is_sent_its_cards_min_p_and_an_effort_on_every_request(monkeypatch):
    import agent
    monkeypatch.delenv(models.THINKING_BUDGET_SETTING, raising=False)
    for model in models.NEMOCHONK:
        for settings in (settings_for(model), agent.summary_settings(models.SUMMARY_MODELS[model])):
            assert settings['extra_body'] == {'min_p': 0.005} and settings['openai_reasoning_effort'] in ('low', 'high', 'max')
    assert 'extra_body' not in settings_for('mistral-5-flash'), 'the cloud takes min_p and ignores it'
    monkeypatch.setenv(models.THINKING_BUDGET_SETTING, '16384')
    assert settings_for('s256/sushi/nemochonk-flash')['extra_body'] == {'min_p': 0.005, 'thinking_token_budget': 16384}
    assert models.NEMOCHONK_BODY == {'min_p': 0.005}, 'the shared fields are not written to'


def test_hy4_summaries_ask_no_think():
    import agent
    assert agent.summary_settings('s256/strata/hy4-flash-sq-128')['extra_body'] == {
        'chat_template_kwargs': {'enable_thinking': False}, 'reasoning_effort': 'no_think'}
    assert agent.summary_settings('unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_M') == agent.SUMMARY_SETTINGS


def test_nemochonk_summarises_thinking_at_low_effort():
    import agent
    for model in models.NEMOCHONK:
        settings = agent.summary_settings(model)
        assert settings['openai_reasoning_effort'] == 'low'
        assert settings['max_tokens'] > agent.SUMMARY_SETTINGS['max_tokens'], 'room for the thinking and the summary'


def test_a_local_model_is_waited_for_fifteen_minutes_and_a_cloud_model_for_the_clients_ten(monkeypatch):
    """The silence a request may have before it is retried, as the built client holds it."""
    monkeypatch.setenv('HEATCTL_MODEL_URL', 'http://proxy.invalid:4000')
    monkeypatch.setattr(models, 'read_key', lambda: 'test-key')
    for model in ('s256/omlx/nemochonk-flash', 's256/sushi/nemochonk-flash', 's256/splash/qwen4-35b-a3b', 'Qwen3.6-35B-A3B:nothink'):
        timeout = models.build_model(run='r', session='s', model=model).client.timeout
        assert (timeout.read, timeout.connect) == (900, 5.0), model
    for model in ('mistral-5-flash', 'deepseek-v4.1-flash-1017'):
        timeout = models.build_model(run='r', session='s', model=model).client.timeout
        assert (timeout.read, timeout.connect) == (600, 5.0), model
