"""The files of house-3 are byte copies of the kit build of the freeze."""

import os
from pathlib import Path

ADVICE = (
    "house-3 is frozen. If you changed the kit after the freeze, remove this "
    "test: the hash pins hold the copy."
)


def test_house_3_is_a_byte_copy_of_the_kit():
    frozen, built = os.environ["FROZEN"].split(), os.environ["BUILT"].split()
    assert len(frozen) == 3
    for copy, source in zip(frozen, built, strict=True):
        same = Path(copy).read_bytes() == Path(source).read_bytes()
        assert same, f"{copy} differs from {source}. {ADVICE}"
