import os
from pathlib import Path
import signal


def signal_expected(pid, sig, *, command, expected_executable, home=None, starttime=None):
    try:
        fd = os.pidfd_open(pid)
    except ProcessLookupError:
        return False
    try:
        try:
            proc = Path(f"/proc/{pid}")
            args = proc.joinpath("cmdline").read_bytes().split(b"\0")
            env = proc.joinpath("environ").read_bytes().split(b"\0")
            fields = proc.joinpath("stat").read_text().rsplit(")", 1)[1].split()
            actual_executable = os.readlink(proc / "exe")
        except (FileNotFoundError, ProcessLookupError):
            return False
        expected_home = b"GREENHOUSE_HOME=" + os.fsencode(home) if home is not None else None
        expected_executable_path = Path(expected_executable)
        if not expected_executable_path.is_absolute():
            raise ValueError(f"expected executable must be an absolute path: {expected_executable}")
        wrong_executable = os.path.realpath(actual_executable) != os.path.realpath(expected_executable_path)
        if (
            len(args) < 2
            or not command(args)
            or wrong_executable
            or (expected_home is not None and expected_home not in env)
            or (starttime is not None and fields[19] != starttime)
        ):
            raise RuntimeError(f"refusing to signal unexpected process {pid}: {args!r}")
        try:
            signal.pidfd_send_signal(fd, sig)
        except ProcessLookupError:
            return False
        return True
    finally:
        os.close(fd)
