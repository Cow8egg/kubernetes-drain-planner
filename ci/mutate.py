"""Break a guarantee per disposable copy and require its named Go test to fail."""
from pathlib import Path
import shutil
import subprocess
import tempfile

CASES = (
    ("engine", "count <= s.Minimum", "count < s.Minimum", "HardConstraints/budget"),
    ("placement", "return len(noderesources", "return true || len(noderesources", "HardConstraints/cpu"),
    ("engine", "(dt + q - 1) / q", "dt / q", "BillingAndBound"),
    ("managed", "if failed > 0 {", "if failed > 0 && passed == 0 {", "ManagedOrders"),
    ("search", "if !stress(", "if false && !stress(", "RiskChangesDecision"),
    ("observe", "if o.Failed {", "if false && o.Failed {", "ObservedReplan"),
    ("replay", "if !reflect.DeepEqual", "if false && !reflect.DeepEqual", "PendingAndReplayTampering"),
)


def challenge(module, before, after, test):
    """Distinguish a failed assertion from compilation or discovery failure."""
    with tempfile.TemporaryDirectory() as work:
        root = Path(work)
        for directory in ("examples", "planner"):
            shutil.copytree(directory, root / directory)
        for filename in ("go.mod", "go.sum"):
            shutil.copy2(filename, root)
        target = root / "planner" / (module + ".go")
        source = target.read_text()
        if source.count(before) != 1:
            raise RuntimeError(f"mutation anchor changed in {module}")
        target.write_text(source.replace(before, after))
        result = subprocess.run(
            ["go", "test", "./planner", "-count=1", "-run", "^Test" + test + "$"],
            cwd=root, text=True, capture_output=True, timeout=300, check=False,
        )
        if result.returncode != 1 or f"--- FAIL: Test{test} " not in result.stdout:
            raise RuntimeError(f"{test} did not reject mutation\n{result.stdout}{result.stderr}")
        print(f"{test} detected mutation", flush=True)


if __name__ == "__main__":
    for case in CASES:
        challenge(*case)
    subprocess.run(["go", "test", "./planner", "-count=1"], check=True, timeout=300)
