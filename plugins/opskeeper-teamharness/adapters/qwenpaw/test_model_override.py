"""Tests for the per-worker model override (per-role-model-routing D4).

Covers: valid mapping applied to the worker prompt and surfaced in the
manager team prompt; unconfigured env = no change (status quo); a
malformed mapping degrades to no override without raising; a role
without an entry is unaffected.
"""

import importlib.util
import os
import sys
import unittest
from pathlib import Path


def _load_plugin():
    path = Path(__file__).with_name("plugin.py")
    spec = importlib.util.spec_from_file_location("opskeeper_model_override_plugin_under_test", path)
    module = importlib.util.module_from_spec(spec)
    sys.modules["opskeeper_model_override_plugin_under_test"] = module
    spec.loader.exec_module(module)
    return module


class ModelOverrideTest(unittest.TestCase):
    def setUp(self):
        self.module = _load_plugin()
        self.saved = {
            k: os.environ.get(k)
            for k in (
                "OPSKEEPER_MODEL_OVERRIDES",
                "AGENTTEAMS_WORKER_ROLE",
                "AGENTTEAMS_AGENT_ROLE",
            )
        }

    def tearDown(self):
        for key, value in self.saved.items():
            if value is None:
                os.environ.pop(key, None)
            else:
                os.environ[key] = value

    def test_unconfigured_env_no_override(self):
        os.environ.pop("OPSKEEPER_MODEL_OVERRIDES", None)
        self.assertEqual(self.module._parse_model_overrides(), {})
        directive = self.module._worker_model_override_directive()
        self.assertEqual(directive, "")

    def test_valid_override_reaches_worker_directive(self):
        os.environ["OPSKEEPER_MODEL_OVERRIDES"] = '{"investigator": "deepseek/deepseek-chat"}'
        os.environ["AGENTTEAMS_WORKER_ROLE"] = "investigator"
        directive = self.module._worker_model_override_directive()
        self.assertIn("provider=deepseek", directive)
        self.assertIn("model=deepseek-chat", directive)
        self.assertIn("investigator", directive)

    def test_role_without_entry_untouched(self):
        os.environ["OPSKEEPER_MODEL_OVERRIDES"] = '{"investigator": "deepseek/deepseek-chat"}'
        os.environ["AGENTTEAMS_WORKER_ROLE"] = "repairer"
        self.assertEqual(self.module._worker_model_override_directive(), "")

    def test_malformed_json_degrades_without_raising(self):
        os.environ["OPSKEEPER_MODEL_OVERRIDES"] = "not json at all"
        self.assertEqual(self.module._parse_model_overrides(), {})
        self.assertEqual(self.module._worker_model_override_directive(), "")

    def test_bad_value_shape_dropped(self):
        os.environ["OPSKEEPER_MODEL_OVERRIDES"] = '{"investigator": "has spaces and !!"}'
        self.assertEqual(self.module._parse_model_overrides(), {})

    def test_manager_team_prompt_carries_override_block(self):
        os.environ["OPSKEEPER_MODEL_OVERRIDES"] = '{"investigator": "deepseek/deepseek-chat"}'
        text = self.module.team_prompt(None)
        self.assertIn("MODEL ROUTING", text)
        self.assertIn("investigator", text)
        self.assertIn("deepseek", text)

    def test_manager_team_prompt_unchanged_when_unconfigured(self):
        os.environ.pop("OPSKEEPER_MODEL_OVERRIDES", None)
        # Compare against a direct read of the prompt asset: the team
        # prompt must be byte-identical when no override is configured.
        base = self.module._read_prompt("team/OPSKEEPER-TEAMS.md")
        self.assertEqual(self.module.team_prompt(None), base)

    def test_worker_prompt_appends_directive(self):
        os.environ["OPSKEEPER_MODEL_OVERRIDES"] = '{"investigator": "zhipu/glm-5.4"}'
        os.environ["AGENTTEAMS_WORKER_ROLE"] = "investigator"
        text = self.module.worker_prompt(None)
        self.assertIn("MODEL ROUTING", text)


if __name__ == "__main__":
    unittest.main()
