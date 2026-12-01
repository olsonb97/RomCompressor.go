import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import build_release


class ReleaseStagingTest(unittest.TestCase):
    def test_replaced_staging_directory_survives(self):
        for build_succeeds in (False, True):
            with self.subTest(build_succeeds=build_succeeds), tempfile.TemporaryDirectory() as directory:
                parent = Path(directory)
                output = parent / "release"

                def replace_staging(command, **kwargs):
                    binary = Path(command[command.index("-o") + 1])
                    staging = binary.parents[2]
                    staging.rename(parent / "moved")
                    staging.mkdir()
                    (staging / "keep.txt").write_bytes(b"keep")
                    if not build_succeeds:
                        raise subprocess.CalledProcessError(1, command)

                with patch.object(build_release.subprocess, "run", replace_staging):
                    if build_succeeds:
                        error = self.assertRaisesRegex(OSError, "staging directory changed")
                    else:
                        error = self.assertRaises(subprocess.CalledProcessError)
                    with error:
                        build_release.build_release(parent, output, "1.2.3", ["windows/amd64"])

                replacement = next(parent.glob(".romcompressor-release-*"))
                self.assertEqual((replacement / "keep.txt").read_bytes(), b"keep")
                self.assertFalse(output.exists())
