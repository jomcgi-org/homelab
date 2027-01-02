"""Compare complete oracle streams. Decode frame lengths only from the reference."""

import filecmp
import struct
import sys


def compare(reference: str, candidate: str) -> None:
    if filecmp.cmp(reference, candidate, shallow=False):
        return
    with open(reference, "rb") as ref, open(candidate, "rb") as cand:
        index = 0
        while header := ref.read(8):
            index += 1
            name_size, size = struct.unpack("<II", header)
            name = ref.read(name_size)
            expected = header + name + ref.read(size)
            actual = cand.read(len(expected))
            if expected == actual:
                continue
            case = f"oracle case {index} {name.decode()}"
            if len(actual) < len(expected):
                sys.exit(f"{case} truncated candidate output")
            at = next(i for i, (a, b) in enumerate(zip(expected, actual)) if a != b)
            sys.exit(
                f"{case} differs at frame byte {at}, "
                f"expected {expected[at : at + 32]!r}, got {actual[at : at + 32]!r}"
            )
        sys.exit(f"oracle extra candidate output after case {index}")


if __name__ == "__main__":
    compare(*sys.argv[1:])
