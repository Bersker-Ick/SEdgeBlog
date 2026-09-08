#!/usr/bin/env python3
"""Run isolated Docker-backed candidate acceptance without provider submission."""
import os
import subprocess
from pathlib import Path

root = Path(__file__).resolve().parents[1]
evidence = root / ".local/ai-operations/candidate-smoke"
evidence.mkdir(parents=True, exist_ok=True)
env = os.environ.copy()
env["SEDGE_AGENT_CANDIDATE_DOCKER_TEST"] = "1"
env["SEDGE_AGENT_CANDIDATE_ROOT"] = str(evidence)
subprocess.run(
    ["go", "test", "-count=1", "-v", "./internal/httpapi", "-run",
     "^TestAgentCandidateDockerHTTPApprovalAndPrivatePreview$", "-timeout", "10m"],
    cwd=root / "apps/core-go", env=env, check=True,
)
