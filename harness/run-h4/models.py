"""The model, reached the way H0 reaches it: through the operator's proxy, with the build key.

The loop runs on the host, so the key stays here and never enters a sandbox. Every request is
tagged for the proxy's spend log, as H0's are, with `harness=H4` and the run and session.

H4 reaches H2's cloud models, Tencent's two and H3's local models, in one of two ways. Claude goes exactly as in H1: the proxy's
Anthropic format, with the betas and settings Claude Code sends. Every other builder goes through the
proxy's OpenAI-compatible format, which each of their vendors speaks, with its family's profile so the
framework sends back its reasoning the way that family expects. Nothing translates one format into the
other inside the proxy, where a failure would read as the model's.
"""

from __future__ import annotations

import os
import shlex
import subprocess
from pathlib import Path

from anthropic import AsyncAnthropic
from openai import AsyncOpenAI, Timeout
from pydantic_ai.models import Model
from pydantic_ai.models.anthropic import AnthropicModel, AnthropicModelSettings
from pydantic_ai.models.openai import OpenAIChatModel, OpenAIChatModelSettings
from pydantic_ai.profiles import merge_profile
from pydantic_ai.profiles.openai import OpenAIModelProfile
from pydantic_ai.profiles.qwen import qwen_model_profile
from pydantic_ai.providers.anthropic import AnthropicProvider
from pydantic_ai.providers.deepseek import DeepSeekProvider
from pydantic_ai.providers.litellm import LiteLLMProvider
from pydantic_ai.providers.zai import ZaiProvider

DEFAULT_MODEL = 'claude-sonnet-5-5'
BETAS = 'interleaved-thinking-2025-05-14,effort-2025-11-24'
"""The two of Claude Code's beta features that change how the model behaves: thinking between tool calls, and
effort. The rest of its list is about Claude Code's own features."""
DEFAULT_KEY_COMMAND = f'/usr/bin/security find-generic-password -a {os.environ.get("USER", "")} -s heatctl-build -w'

LOCAL_MODELS = ('Qwen3.8-27B-ISTA-f16kv:thinking-medium', 'halogen-qwen3.8-flash-next', 'ds4-deepseek-v4-flash',
                'Qwen3.6-35B-A3B:coding', 'unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_M',
                's256/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF:IQ3_S', 's256/unsloth/Inkling-2-Mini-GGUF:UD-Q4_K_M', 's256/unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_M', 's256/ISTA-DASLab/Qwen3.8-27B-GSQ-RCO-GGUF:IQ3_S', 's256/strata/hy4-flash-sq-128', 's256/strata/unsloth-ud-q6_k_xl',
                's256/strata/Qwen3.8-Flash-Next IQ3_S', 's256/splash/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF:IQ3_S',
                's256/splash/unsloth/Ornith-1.5-122B-GGUF:UD-Q4_K_XL', 's256/splash/qwen4-35b-a3b',
                's256/strata/hy4-flash', 's256/strata/qwen3.8-flash-next-q6', 's256/splash/qwen3.8-27b',
                's256/sushi/deepseek-v4.1-flash', 's256/sushi/hy4-flash', 's256/sushi/deepseek-v4.1-flash-loop',
                's256/sushi/nemochonk-flash-422b-a24b', 's256/omlx/nemochonk-flash', 's256/omlx/muse-glimmer-1.5-30b',
                's256/sushi/nemochonk-flash')
"""H3's builders, as the proxy names them: the two Qwen 3.8 models, then DeepSeek V4 Flash, served on halogen's
machine by another engine with its own quantisation, then Qwen 3.6 35B, Qwen 3.8 27B in Unsloth's Q4 quantisation and
Qwen 3.8 Flash Next in ISTA's IQ3_S, Inkling 2 Mini in Unsloth's Q4, the same 27B again with a 16-bit KV cache and its default thinking, ISTA's IQ3_S of
the 27B with the same settings, Hunyuan 4 Flash served by Strata, and Qwen 3.8 Flash Next in Unsloth's UD-Q6_K_XL on Strata,
and the same Flash Next in ISTA's IQ3_S on Strata (30 November 2026), and on Splash under the name the proxy gave it on
2 December 2026,
and Ornith 1.5 122B in Unsloth's UD-Q4_K_XL on Splash (3 December 2026), and Qwen 4 35B-A3B on Splash (4 December 2026),
and Hunyuan 4 Flash on Strata under the name the proxy gave it on 5 December 2026,
and Flash Next Q6 on Strata under its new name of the same day,
and Qwen 3.8 27B in 8 bits on Splash (7 December 2026),
and DeepSeek V4.1 Flash at 2.7 bits a weight, served by Sushi (10 December 2026),
and Hunyuan 4 Flash at 4 bits a weight, served by Sushi (11 December 2026),
trials outside the counted builds."""

SUMMARY_MODELS = {
    'Qwen3.8-27B-ISTA-f16kv:thinking-medium': 'Qwen3.8-27B-ISTA-f16kv:reasoning',
    'halogen-qwen3.8-flash-next': 'halogen-qwen3.8-flash-next',
    'ds4-deepseek-v4-flash': 'ds4-deepseek-v4-flash',
    'Qwen3.6-35B-A3B:coding': 'Qwen3.6-35B-A3B:nothink',
    'unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_M': 'unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_M',  # honours `enable_thinking: false` itself
    's256/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF:IQ3_S': 's256/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF:IQ3_S',  # so does this one
    's256/unsloth/Inkling-2-Mini-GGUF:UD-Q4_K_M': 's256/unsloth/Inkling-2-Mini-GGUF:UD-Q4_K_M',  # thinks even with `enable_thinking: false`
    's256/unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_M': 's256/unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_M',  # honours `enable_thinking: false`
    's256/ISTA-DASLab/Qwen3.8-27B-GSQ-RCO-GGUF:IQ3_S': 's256/ISTA-DASLab/Qwen3.8-27B-GSQ-RCO-GGUF:IQ3_S',  # so does this one
    's256/strata/hy4-flash-sq-128': 's256/strata/hy4-flash-sq-128',  # and this one
    's256/strata/unsloth-ud-q6_k_xl': 's256/strata/unsloth-ud-q6_k_xl',  # and this one
    's256/strata/Qwen3.8-Flash-Next IQ3_S': 's256/strata/Qwen3.8-Flash-Next IQ3_S',  # and this one (probed 30 November 2026)
    's256/splash/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF:IQ3_S': 's256/splash/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF:IQ3_S',  # the Splash model above under another name
    's256/splash/unsloth/Ornith-1.5-122B-GGUF:UD-Q4_K_XL': 's256/splash/unsloth/Ornith-1.5-122B-GGUF:UD-Q4_K_XL',  # honours `enable_thinking: false` (probed 3 December 2026)
    's256/splash/qwen4-35b-a3b': 's256/splash/qwen4-35b-a3b',  # honours `enable_thinking: false` (probed 4 December 2026)
    's256/strata/hy4-flash': 's256/strata/hy4-flash',  # the Strata model above under its new name
    's256/strata/qwen3.8-flash-next-q6': 's256/strata/qwen3.8-flash-next-q6',  # Flash Next Q6 on Strata under its new name
    's256/splash/qwen3.8-27b': 's256/splash/qwen3.8-27b',  # taken as the other 27B names': honours `enable_thinking: false`; not probed
    's256/sushi/deepseek-v4.1-flash': 's256/sushi/deepseek-v4.1-flash',  # honours `enable_thinking: false` (probed 10 December 2026)
    's256/sushi/hy4-flash': 's256/sushi/hy4-flash',  # so does this one (probed 11 December 2026)
    's256/sushi/deepseek-v4.1-flash-loop': 's256/sushi/deepseek-v4.1-flash-loop',  # taken as the plain one's; not probed
    's256/sushi/nemochonk-flash-422b-a24b': 's256/sushi/nemochonk-flash-422b-a24b',  # its own; not probed
    's256/omlx/nemochonk-flash': 's256/omlx/nemochonk-flash',  # the same model in another quantization (oq4e), on oMLX; not probed
    's256/sushi/nemochonk-flash': 's256/sushi/nemochonk-flash',  # the same model at 2.4 bits a weight on Sushi; its summaries think at low effort (agent.py)
    's256/omlx/muse-glimmer-1.5-30b': 's256/omlx/muse-glimmer-1.5-30b',  # thinks even with `enable_thinking: false` (944 tokens on a two-sentence summary, probed 19 December 2026)
}
"""The model that writes the summary when a builder's context is compacted. The first builder's own name is an alias
that sets thinking on and overrides what a request asks, so its summaries come from another alias of the same
server that answers without thinking; the second and the third honour `enable_thinking: false` themselves."""

CONTEXT_WINDOWS = {
    'Qwen3.8-27B-ISTA-f16kv:thinking-medium': 147_456,
    'Qwen3.8-27B-ISTA-f16kv:reasoning': 147_456,
    'halogen-qwen3.8-flash-next': 262_144,
    'ds4-deepseek-v4-flash': 126_000,
    'Qwen3.6-35B-A3B:coding': 262_144,
    'Qwen3.6-35B-A3B:nothink': 262_144,
    'unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_M': 262_144,
    's256/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF:IQ3_S': 262_144,
    's256/unsloth/Inkling-2-Mini-GGUF:UD-Q4_K_M': 1_010_000,
    's256/unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_M': 262_144,
    's256/ISTA-DASLab/Qwen3.8-27B-GSQ-RCO-GGUF:IQ3_S': 262_144,
    's256/strata/hy4-flash-sq-128': 262_144,  # 524,288 for 9d3a; the author cut Strata's window to 256k on 27 November 2026
    's256/strata/unsloth-ud-q6_k_xl': 524_288,
    's256/strata/Qwen3.8-Flash-Next IQ3_S': 524_288,  # by the author, 30 November 2026; the proxy lists none
    's256/splash/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF:IQ3_S': 262_144,  # Splash's context length as the author set it, 2 December 2026; the proxy lists none
    's256/splash/unsloth/Ornith-1.5-122B-GGUF:UD-Q4_K_XL': 262_144,  # by the author, 3 December 2026; the proxy lists none
    's256/splash/qwen4-35b-a3b': 1_048_576,  # by the author, 4 December 2026, as the proxy lists it
    's256/strata/hy4-flash': 262_144,  # taken as the older name's; the proxy lists none (5 December 2026)
    's256/strata/qwen3.8-flash-next-q6': 524_288,  # taken as the older name's (`s256/strata/unsloth-ud-q6_k_xl`); the proxy lists none (5 December 2026)
    's256/splash/qwen3.8-27b': 262_144,  # taken as the other 27B names'; not read off the server (7 December 2026)
    's256/sushi/deepseek-v4.1-flash': 1_000_000,  # as the proxy lists it (10 December 2026)
    's256/sushi/hy4-flash': 1_048_576,  # as the proxy lists it (11 December 2026)
    's256/sushi/deepseek-v4.1-flash-loop': 1_000_000,  # as the proxy lists it (18 December 2026)
    's256/sushi/nemochonk-flash-422b-a24b': 1_048_576,  # as the proxy lists it (18 December 2026)
    's256/omlx/nemochonk-flash': 327_680,  # as the proxy lists it (21 December 2026); 262,144 until then, in the builds before
    's256/sushi/nemochonk-flash': 1_048_576,  # as the proxy lists it (20 December 2026)
    's256/omlx/muse-glimmer-1.5-30b': 1_048_576,  # as the proxy lists it (19 December 2026)
}
"""Each model's context window in tokens, read off its server (`--ctx-size`, and `/v1/models`). The framework assumes
200,000 for a model it does not know, which for the first builder is past its real window."""
CONTEXT_WINDOW_SETTING = 'HEATCTL_CONTEXT_WINDOW'
"""Set to a number of tokens, it replaces every window above: for a run that tries compaction with a small one."""


def context_window(model: str) -> int:
    return int(os.environ.get(CONTEXT_WINDOW_SETTING) or CONTEXT_WINDOWS[model])


def local_profile(name: str, model: str) -> OpenAIModelProfile:
    """The framework's Qwen profile, with the model's real context window and one system message. The loop sends two
    system messages at the start of every request (the instructions, then the project's path), and the first model's
    chat template accepts a system message only at the start of the conversation: its second one raises "System
    message must be at the beginning". The framework merges consecutive leading system messages when the profile
    says the API takes only one."""
    return OpenAIModelProfile(
        **(qwen_model_profile(name) or {}),
        openai_chat_supports_multiple_system_messages=False,
        context_window=context_window(model),
    )


MISTRAL_CLOUD = {'context_window': 1_048_576, 'openai_chat_send_back_thinking_parts': 'field',
                 'openai_chat_thinking_field': 'reasoning_content'}
"""The two Mistral 5 models from the cloud: their window, and the field their thinking goes back in."""


PROFILES = {
    'gpt-6-luna': lambda: LiteLLMProvider.model_profile('openai/gpt-6-luna'),
    'gemini-4-carbon': lambda: LiteLLMProvider.model_profile('google/gemini-4-carbon'),
    # Gemini 4 Neon, with Carbon's handling: Google's profile by its name, and the settings every cloud builder gets.
    'gemini-4-neon': lambda: LiteLLMProvider.model_profile('google/gemini-4-neon'),
    # Gemini 4 Hydrogen, on the proxy since 3 December 2026, the same way.
    'gemini-4-hydrogen': lambda: LiteLLMProvider.model_profile('google/gemini-4-hydrogen'),
    # The maker's own name for this model is `deepseek-flash`, whose model version is DeepSeek-V4.1-Flash-1017.
    'deepseek-v4.1-flash-1017': lambda: DeepSeekProvider.model_profile('deepseek-flash'),
    'glm-5.3': lambda: ZaiProvider.model_profile('glm-5.3'),
    'mimo-v2.6-pro': lambda: LiteLLMProvider.model_profile('mimo-v2.6-pro'),
    # The two families' smaller models, added after the six were built, each with its family's profile.
    'glm-5.3-flash': lambda: ZaiProvider.model_profile('glm-5.3-flash'),
    # GLM 5.4, on the proxy since 2 December 2026, with the profile and settings of GLM 5.3 (the author's choice). The
    # framework knows 5.3's window by its name and would assume 200,000 for 5.4, so 5.3's is given; the proxy lists none.
    'glm-5.4': lambda: merge_profile(ZaiProvider.model_profile('glm-5.3'), {'context_window': 1_000_000}),
    'mimo-v2.6-flash': lambda: LiteLLMProvider.model_profile('mimo-v2.6-flash'),
    # SubQ's Savant 1.4, on the proxy since 2 December 2026. The framework has no profile for its maker, so it gets the
    # one OpenAI-compatible endpoints share, with the window its maker's page gives; the proxy lists none.
    'subq-savant-1.4': lambda: merge_profile(LiteLLMProvider.model_profile('subq-savant-1.4'), {'context_window': 4_000_000}),
    # The two local models of H3, as the proxy names them, both Qwen 3.8, with the framework's profile for the family.
    'Qwen3.8-27B-ISTA-f16kv:thinking-medium': lambda: local_profile('qwen3.8-27b', 'Qwen3.8-27B-ISTA-f16kv:thinking-medium'),
    'Qwen3.8-27B-ISTA-f16kv:reasoning': lambda: local_profile('qwen3.8-27b', 'Qwen3.8-27B-ISTA-f16kv:reasoning'),
    'halogen-qwen3.8-flash-next': lambda: local_profile('qwen3.8-flash-next', 'halogen-qwen3.8-flash-next'),
    # The local DeepSeek gets the cloud DeepSeek's profile, with its real window. Its server takes two leading system
    # messages, so they are not merged.
    'ds4-deepseek-v4-flash': lambda: merge_profile(DeepSeekProvider.model_profile('deepseek-flash'),
                                                   {'context_window': context_window('ds4-deepseek-v4-flash')}),
    # DeepSeek V4.1 Flash served by Sushi, the same way: the maker's profile, its window as the proxy lists it. It
    # takes two leading system messages (probed 10 December 2026).
    's256/sushi/deepseek-v4.1-flash': lambda: merge_profile(DeepSeekProvider.model_profile('deepseek-flash'),
                                                            {'context_window': context_window('s256/sushi/deepseek-v4.1-flash')}),
    # The same model on Sushi behind the operator's looping adapter (18 December 2026), taken as the plain one.
    's256/sushi/deepseek-v4.1-flash-loop': lambda: merge_profile(DeepSeekProvider.model_profile('deepseek-flash'),
                                                                 {'context_window': context_window('s256/sushi/deepseek-v4.1-flash-loop')}),
    # Qwen 3.6 35B, with the window its server gives it, and the alias that writes its summaries.
    'Qwen3.6-35B-A3B:coding': lambda: local_profile('qwen3.6-35b', 'Qwen3.6-35B-A3B:coding'),
    'Qwen3.6-35B-A3B:nothink': lambda: local_profile('qwen3.6-35b', 'Qwen3.6-35B-A3B:nothink'),
    # Qwen 3.8 27B in Unsloth's Q4 quantisation, with the framework's profile for the family.
    'unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_M': lambda: local_profile('qwen3.8-27b', 'unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_M'),
    # Qwen 3.8 Flash Next in ISTA's IQ3_S quantisation, with the framework's profile for the family.
    's256/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF:IQ3_S': lambda: local_profile('qwen3.8-flash-next', 's256/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF:IQ3_S'),
    # Inkling 2 Mini in Unsloth's Q4 quantisation, with the profile H3 gave Inkling.
    's256/unsloth/Inkling-2-Mini-GGUF:UD-Q4_K_M': lambda: local_profile('inkling-2-mini', 's256/unsloth/Inkling-2-Mini-GGUF:UD-Q4_K_M'),
    # The same 27B behind another alias: a 16-bit KV cache, thinking at the server's default, no thinking budget.
    's256/unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_M': lambda: local_profile('qwen3.8-27b', 's256/unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_M'),
    # The 27B in 8 bits on Splash, by the author's word (7 December 2026).
    's256/splash/qwen3.8-27b': lambda: local_profile('qwen3.8-27b', 's256/splash/qwen3.8-27b'),
    # ISTA's IQ3_S of the 27B, served as the one above: a 16-bit KV cache, thinking at xhigh.
    's256/ISTA-DASLab/Qwen3.8-27B-GSQ-RCO-GGUF:IQ3_S': lambda: local_profile('qwen3.8-27b', 's256/ISTA-DASLab/Qwen3.8-27B-GSQ-RCO-GGUF:IQ3_S'),
    # Hunyuan 4 Flash served by Strata on the author's machine: the cloud model's profile, with its window.
    's256/strata/hy4-flash-sq-128': lambda: merge_profile(LiteLLMProvider.model_profile('hy4-flash'), {'context_window': context_window('s256/strata/hy4-flash-sq-128')}),
    's256/strata/hy4-flash': lambda: merge_profile(LiteLLMProvider.model_profile('hy4-flash'), {'context_window': context_window('s256/strata/hy4-flash')}),
    # The same model served by Sushi at 4 bits a weight, the same way. It takes two leading system messages (probed 11 December 2026).
    's256/sushi/hy4-flash': lambda: merge_profile(LiteLLMProvider.model_profile('hy4-flash'), {'context_window': context_window('s256/sushi/hy4-flash')}),
    # A 422B-A24B model on Sushi (18 December 2026), reached as Hunyuan is: it answers a tool turn with `reasoning_content`.
    's256/sushi/nemochonk-flash-422b-a24b': lambda: merge_profile(LiteLLMProvider.model_profile('nemochonk-flash'),
                                                                  {'context_window': context_window('s256/sushi/nemochonk-flash-422b-a24b')}),
    's256/omlx/nemochonk-flash': lambda: merge_profile(LiteLLMProvider.model_profile('nemochonk-flash'),
                                                       {'context_window': context_window('s256/omlx/nemochonk-flash')}),
    # The same model at 2.4 bits a weight on Sushi, under the proxy's name of 20 December 2026.
    's256/sushi/nemochonk-flash': lambda: merge_profile(LiteLLMProvider.model_profile('nemochonk-flash'),
                                                        {'context_window': context_window('s256/sushi/nemochonk-flash')}),
    # A worker in Qwen 4's place: its template takes two leading system messages, it calls tools, and its thinking
    # comes in `reasoning_content` (probed 19 December 2026).
    's256/omlx/muse-glimmer-1.5-30b': lambda: OpenAIModelProfile(context_window=context_window('s256/omlx/muse-glimmer-1.5-30b')),
    # Qwen 3.8 Flash Next in Unsloth's UD-Q6_K_XL, served by Strata, with the framework's profile for the family.
    's256/strata/qwen3.8-flash-next-q6': lambda: local_profile('qwen3.8-flash-next', 's256/strata/qwen3.8-flash-next-q6'),
    's256/strata/unsloth-ud-q6_k_xl': lambda: local_profile('qwen3.8-flash-next', 's256/strata/unsloth-ud-q6_k_xl'),
    's256/strata/Qwen3.8-Flash-Next IQ3_S': lambda: local_profile('qwen3.8-flash-next', 's256/strata/Qwen3.8-Flash-Next IQ3_S'),
    's256/splash/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF:IQ3_S': lambda: local_profile('qwen3.8-flash-next', 's256/splash/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF:IQ3_S'),
    # Ornith 1.5 122B in Unsloth's UD-Q4_K_XL, served by Splash. The framework has no profile for its family, so it gets
    # what Inkling got: the local models' profile, one system message and its real window.
    's256/splash/unsloth/Ornith-1.5-122B-GGUF:UD-Q4_K_XL': lambda: local_profile('ornith-1.5-122b', 's256/splash/unsloth/Ornith-1.5-122B-GGUF:UD-Q4_K_XL'),
    # Qwen 4 35B-A3B, served by Splash, with the framework's profile for the family.
    's256/splash/qwen4-35b-a3b': lambda: local_profile('qwen4-35b-a3b', 's256/splash/qwen4-35b-a3b'),
    # Mistral 5 Nemochonk Flash and Mistral 5 Nano from the cloud, on the proxy since 20 December 2026: the Sushi model's profile,
    # with the 1,048,576-token window the proxy lists for both (the author: "1M ctx both"). Their thinking goes back in
    # `reasoning_content` whatever field it came in: the cloud gives it in `reasoning` at times and drops that field when it is sent
    # back (3e94's lead, 20 December 2026); it is still read from either.
    'mistral-5-flash': lambda: merge_profile(LiteLLMProvider.model_profile('nemochonk-flash'), MISTRAL_CLOUD),
    'mistral-5-nano': lambda: merge_profile(LiteLLMProvider.model_profile('nemochonk-flash'), MISTRAL_CLOUD),
    # Tencent's two, added to H2 later. Both answer a tool turn whether their reasoning goes back or not.
    'hy4': lambda: LiteLLMProvider.model_profile('hy4'),
    'hy4-flash': lambda: LiteLLMProvider.model_profile('hy4-flash'),
}
"""The builders other than Claude, as the proxy names them, and the profile the framework uses for each: how
the model takes tool schemas and how its reasoning goes back to it. DeepSeek and GLM get their makers' own,
which send the reasoning back in `reasoning_content`, as DeepSeek requires on every turn with tools; a name
the generic profile reads (`deepseek-v4.1-…` is not `deepseek-v4-…`) would turn DeepSeek's thinking off.
The framework has no profile for Xiaomi or Tencent, so MiMo and Hunyuan get the one OpenAI-compatible endpoints share."""
FAMILIES = tuple(PROFILES)

OUTPUT_LIMIT = 128_000
"""Claude Code's limit for Sonnet, and within what every builder allows: Luna and GLM 128,000, MiMo 131,072,
DeepSeek 384,000, Carbon more."""

CLAUDE_SETTINGS = AnthropicModelSettings(
    max_tokens=OUTPUT_LIMIT,
    anthropic_effort='medium',
    # Thinking adaptive, its text left out of the response: the tokens are still spent and counted. The
    # SDK's type for this setting has no `display`, so it goes in the body as it is.
    extra_body={'thinking': {'type': 'adaptive', 'display': 'omitted'}},
)
"""What Claude Code sends for the same model, read off a request of Claude Code 2.1.309 on 8 November 2026.
Sent unset, the model thinks without a limit and spends the whole response on it before it does anything."""

OTHER_SETTINGS = OpenAIChatModelSettings(max_tokens=OUTPUT_LIMIT, openai_reasoning_effort='medium')

ONE_CALL_AT_A_TIME = ('gpt-6-luna',)
"""Models asked for one tool call per response. Luna's parallel calls reach a streamed session with every call's
arguments empty (`''`), through the proxy since some time after 11 November 2026: the framework refuses them, and after
two refused shell calls the session ends. Not streamed, or one call at a time, they arrive whole."""
ONE_CALL_SETTINGS = OpenAIChatModelSettings(max_tokens=OUTPUT_LIMIT, openai_reasoning_effort='medium', parallel_tool_calls=False)
"""The same request for every other builder: reasoning at medium effort, the same output limit. What each
model's service makes of it is read off its logged requests, not assumed."""


HIGH_EFFORT = ('subq-savant-1.4', 'mistral-5-flash', 'mistral-5-nano')
"""Cloud models asked for high effort where the others get medium. Savant always reasons and its maker's page lists
`low`, `high` (its default) and `max`: no `medium`. Through the proxy `medium` is answered all the same (2 December
2026), but what it is taken as is not known, so the default is asked by name. No temperature is sent, as for every
builder: Savant samples at 1 and refuses another value. The two Mistral 5 models from the cloud refuse `medium` through the proxy ("invalid mistral provider options",
400) and take `low`, `high` and `max` (20 December 2026)."""
HIGH_EFFORT_SETTINGS = OpenAIChatModelSettings(max_tokens=OUTPUT_LIMIT, openai_reasoning_effort='high')

LOCAL_OUTPUT_LIMIT = 32_768
"""The author's limit for the local models, 32k: within what both allow (halogen caps `max_tokens` at 65,536 and
defaults to 8,192, so a limit is always sent; the other model's whole context is 147,456 tokens). Lower than the
128,000 of the other builders, and a ceiling, not a target."""

LOCAL_SETTINGS = OpenAIChatModelSettings(max_tokens=LOCAL_OUTPUT_LIMIT)
"""The same request for every local model (the local DeepSeek too, whose server would take it), with no `reasoning_effort`: the proxy refuses it for the second model
(`UnsupportedParamsError`), and the first model's thinking and sampling are its llama-swap alias's
(`chat_template_kwargs`, temperature 1.0, top-p 0.95), not this parameter's. What the second model thinks by
default is read off its logged requests, not assumed."""


LOCAL_EFFORT = ('unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_M', 's256/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF:IQ3_S', 's256/unsloth/Inkling-2-Mini-GGUF:UD-Q4_K_M')
"""Local models with no alias that sets their thinking effort, so the request asks for it. Inkling's template does not
render it (the prompt's size is the same at every effort), yet `high` thought about twice as long as no effort sent."""
LOCAL_EFFORT_SETTINGS = OpenAIChatModelSettings(max_tokens=LOCAL_OUTPUT_LIMIT, openai_reasoning_effort='medium')

LOCAL_XHIGH = ('s256/unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_M', 's256/ISTA-DASLab/Qwen3.8-27B-GSQ-RCO-GGUF:IQ3_S', 's256/splash/qwen3.8-27b')
"""Local models asked for `xhigh`: the server's default for this alias, which the author set (25 November 2026), sent so
that the run's record shows it. On its server no effort sent renders the same prompt as `high` and `xhigh`."""
LOCAL_XHIGH_OUTPUT_LIMIT = 65_536
"""The output limit for the xhigh model, thinking included: twice the other local models' 32,768. Its first plan at xhigh
thought 31,607 tokens of a 31,779-token reply (`1895`, void), and with no thinking budget on the server a limit still
stops a reply that never ends. The author's choice, 25 November 2026."""
LOCAL_XHIGH_SETTINGS = OpenAIChatModelSettings(max_tokens=LOCAL_XHIGH_OUTPUT_LIMIT, openai_reasoning_effort='xhigh')

LOCAL_64K = ('s256/strata/hy4-flash-sq-128', 's256/strata/hy4-flash', 's256/sushi/hy4-flash', 's256/sushi/nemochonk-flash-422b-a24b',
             's256/omlx/nemochonk-flash', 's256/sushi/nemochonk-flash')
"""Local models asked for high effort with the xhigh models' output limit. Hunyuan 4 Flash knows `high`, its default, and
`no_think`. Until 2 December 2026 `medium` was asked, which it does not have: on Strata it rendered the same prompt and
thought about as long on a small question (25 November 2026), so the default was what it got."""
LOCAL_64K_SETTINGS = OpenAIChatModelSettings(max_tokens=LOCAL_XHIGH_OUTPUT_LIMIT, openai_reasoning_effort='high')

LOCAL_64K_SERVER_EFFORT = ('s256/strata/unsloth-ud-q6_k_xl', 's256/strata/qwen3.8-flash-next-q6', 's256/strata/Qwen3.8-Flash-Next IQ3_S',
                           's256/splash/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF:IQ3_S',
                           's256/splash/unsloth/Ornith-1.5-122B-GGUF:UD-Q4_K_XL')
"""Local models sent no effort at all, so the server's default decides (the author's choice for Flash Next Q6 on Strata,
26 November 2026: every setting left to Strata's defaults; there no effort renders the same prompt as high and xhigh),
within the xhigh models' output limit. The third is Flash Next on Splash as the author set it on 2 December 2026: thinking
medium with a 32,768-token budget on the server, so no effort is sent and a reply has room for the budget and an answer
(the same model's older name above asks `medium` within 32,768 output). The fourth is Ornith 1.5 122B on Splash: its
template renders no effort (the same prompt size at every one, 3 December 2026) and it thinks by default."""
LOCAL_64K_SERVER_EFFORT_SETTINGS = OpenAIChatModelSettings(max_tokens=LOCAL_XHIGH_OUTPUT_LIMIT)

LOCAL_64K_MEDIUM = ('s256/splash/qwen4-35b-a3b', 's256/sushi/deepseek-v4.1-flash', 's256/sushi/deepseek-v4.1-flash-loop',
                    's256/omlx/muse-glimmer-1.5-30b')
"""Local models asked for medium effort with the xhigh models' output limit. Qwen 4 35B-A3B on Splash, by the author's
choice of 4 December 2026: medium effort sent by H4, with a 32,768-token thinking budget. Its prompt hardly changes
with the effort (24 tokens at every one but xhigh's 25), but the server acts on it: llama-swap's `:nothink` alias of
the same model is `reasoning_effort: none`, and its own default is high. DeepSeek V4.1 Flash on Sushi gets the same,
for a trial of 10 December 2026: its prompt is the same size at every effort, and the server acts on it all the same
(on one small question 205 thinking tokens at low, 2,053 at high, 2,596 with none sent)."""
LOCAL_64K_MEDIUM_SETTINGS = OpenAIChatModelSettings(max_tokens=LOCAL_XHIGH_OUTPUT_LIMIT, openai_reasoning_effort='medium')

COMPACT_AT_FOR = {model: 1 - LOCAL_XHIGH_OUTPUT_LIMIT / CONTEXT_WINDOWS[model]
                  for model in LOCAL_XHIGH + LOCAL_64K + LOCAL_64K_SERVER_EFFORT + LOCAL_64K_MEDIUM}
"""Models whose history is summarised earlier than the usual 90 % of the window: early enough that a reply of the whole
output limit still fits after the prompt (0.75 for the xhigh model: 196,608 of 262,144)."""


def is_claude(model: str) -> bool:
    return model.startswith('claude-')


def model_name(model: str | None = None) -> str:
    return model or os.environ.get('HEATCTL_MODEL', DEFAULT_MODEL)


NEMOCHONK = ('s256/sushi/nemochonk-flash-422b-a24b', 's256/omlx/nemochonk-flash', 's256/sushi/nemochonk-flash')
"""Mistral 5 Nemochonk Flash, as the local servers serve it."""
NEMOCHONK_BODY = {'min_p': 0.005}
"""Sent with every request to them. The model card asks for temperature 1, top-p 1, `min_p` 0.005 and an explicit
`reasoning_effort`; the servers' defaults are the first two, and `min_p` cannot be set on the server (the author, 21 December
2026). Through the proxy Sushi acts on it: with 1.0, which leaves the likeliest token alone, three answers were the same, and
three differed without. The same model from the cloud takes the field and does nothing with it, so it is not sent there."""


def with_body(settings: OpenAIChatModelSettings, **fields: object) -> OpenAIChatModelSettings:
    """The same settings with more fields in the request's body, beside those already there."""
    return OpenAIChatModelSettings(**{**settings, 'extra_body': {**(settings.get('extra_body') or {}), **fields}})


LOCAL_TIMEOUT = Timeout(900, connect=5.0)
"""How long a request to a local model may go with nothing received: 15 minutes, where the client's own default is 10; connecting still gives
up after 5 seconds. A reply that streams never meets it; one the server holds back does: oMLX sent nothing for ten minutes while
the Mac drew a steady 190 W, and the retry threw the reply away (27b0, 21 December 2026; bfc2 had the same). The proxy allows 15 minutes too
(the author). A stall that is not a slow reply now costs 15 minutes of a part's 90 rather than 10. The cloud models keep the default."""


THINKING_BUDGET_SETTING = 'HEATCTL_THINKING_BUDGET'
"""Set to a number of tokens, every request of a model other than Claude asks the server to end its thinking there
(`thinking_token_budget`). Strata honours it per request: Hunyuan 4 Flash thought 318 tokens with a budget of 300
against 2,862 without (27 November 2026). Hy4-Flash's `reasoning_effort` has only `high` and `no_think`; this is how a
run asks for less thinking than the server's own cap. Unset, the server's cap alone."""


def settings_for(model: str) -> AnthropicModelSettings | OpenAIChatModelSettings:
    settings = base_settings_for(model)
    if model in NEMOCHONK:
        settings = with_body(settings, **NEMOCHONK_BODY)
    budget = os.environ.get(THINKING_BUDGET_SETTING)
    if budget and not is_claude(model):
        settings = with_body(settings, thinking_token_budget=int(budget))
    return settings


def base_settings_for(model: str) -> AnthropicModelSettings | OpenAIChatModelSettings:
    if is_claude(model):
        return CLAUDE_SETTINGS
    if model not in FAMILIES:
        raise ValueError(f'{model} is not one of the builders H4 knows: claude-*, {", ".join(FAMILIES)}')
    if model in LOCAL_XHIGH:
        return LOCAL_XHIGH_SETTINGS
    if model in LOCAL_64K:
        return LOCAL_64K_SETTINGS
    if model in LOCAL_64K_SERVER_EFFORT:
        return LOCAL_64K_SERVER_EFFORT_SETTINGS
    if model in LOCAL_64K_MEDIUM:
        return LOCAL_64K_MEDIUM_SETTINGS
    if model in LOCAL_EFFORT:
        return LOCAL_EFFORT_SETTINGS
    if model in LOCAL_MODELS or model in SUMMARY_MODELS.values():
        return LOCAL_SETTINGS
    if model in HIGH_EFFORT:
        return HIGH_EFFORT_SETTINGS
    if model in ONE_CALL_AT_A_TIME:
        return ONE_CALL_SETTINGS
    return OTHER_SETTINGS


def load_env(path: str | None = None) -> None:
    """Read the operator's private settings, `KEY=VALUE` lines, as `build.sh` does; the environment wins."""
    file = Path(path or os.environ.get('HEATCTL_ENV') or Path.home() / '.config/heatctl/build.env')
    if not file.is_file():
        return
    for line in file.read_text().splitlines():
        line = line.strip()
        if line and not line.startswith('#') and '=' in line:
            name, _, value = line.partition('=')
            os.environ.setdefault(name.strip(), value.strip().strip('"\''))


def read_key() -> str:
    command = os.environ.get('HEATCTL_KEY_COMMAND') or DEFAULT_KEY_COMMAND
    return subprocess.run(shlex.split(command), capture_output=True, text=True, check=True).stdout.strip()


def build_model(*, run: str, session: str, model: str | None = None) -> Model:
    """A model whose requests are tagged with the run and session, one client per session."""
    name = model_name(model)
    settings_for(name)  # refuses a model H4 does not know before any request
    url = os.environ['HEATCTL_MODEL_URL']
    tags = {'x-litellm-tags': f'heatctl,harness=H4,run={run},session={session}'}
    if is_claude(name):
        client = AsyncAnthropic(
            api_key=read_key(), base_url=url, default_headers={**tags, 'anthropic-beta': BETAS}, max_retries=2
        )
        return AnthropicModel(name, provider=AnthropicProvider(anthropic_client=client))
    local = name in LOCAL_MODELS or name in SUMMARY_MODELS.values()
    client = AsyncOpenAI(api_key=read_key(), base_url=url.rstrip('/') + '/v1', default_headers=tags, max_retries=2,
                         **({'timeout': LOCAL_TIMEOUT} if local else {}))
    return OpenAIChatModel(
        name,
        provider=LiteLLMProvider(openai_client=client),
        profile=PROFILES[name](),
    )
