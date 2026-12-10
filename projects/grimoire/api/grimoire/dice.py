"""Bounded ASCII dice formulas and server-owned randomness."""

import re
import secrets
from dataclasses import dataclass
from typing import Literal, Protocol, TypedDict

MAX_FORMULA_LENGTH = 64
MAX_MODIFIER = 1000
MAX_TOTAL_DICE = 100
_DIE_TERM = re.compile(r"([0-9]*)d([0-9]+)(?:(kh|kl|dh|dl)([0-9]+)|(adv|dis))?")
_INT_TERM = re.compile(r"[0-9]+")
_SPLIT_OPS = re.compile(r"[ \t]*([+-])[ \t]*")


class DiceFormulaError(ValueError):
    """A rejected formula, with a reason safe to return to the caller."""


class DiceRng(Protocol):
    def randint(self, a: int, b: int) -> int: ...


class DiceResult(TypedDict):
    formula: str
    total: int
    rolls: list[int]
    kept: list[int]
    modifier: int


@dataclass(frozen=True)
class DiceTerm:
    sign: Literal[1, -1]
    count: int
    sides: int
    mode: Literal["kh", "kl", "dh", "dl", "adv", "dis"] | None
    keep: int
    canonical: str


@dataclass(frozen=True)
class DiceFormula:
    formula: str
    count: int
    sides: int
    mode: Literal["kh", "kl", "dh", "dl", "adv", "dis"] | None
    keep: int
    modifier: int
    terms: tuple[DiceTerm, ...] = ()


def _parse_die_term(raw: str, sign: Literal[1, -1]) -> DiceTerm:
    match = _DIE_TERM.fullmatch(raw)
    if match is None:
        raise DiceFormulaError(
            "expected NdM (or dM), optional khK/klK/dhK/dlK/adv/dis, and optional +/- terms"
        )
    count = int(match[1]) if match[1] else 1
    sides = int(match[2])
    if not 1 <= count <= 100:
        raise DiceFormulaError("dice count must be between 1 and 100")
    if not 1 <= sides <= 1000:
        raise DiceFormulaError("die sides must be between 1 and 1000")
    mode = match[3] or match[5]
    if mode in ("adv", "dis"):
        if count != 1:
            raise DiceFormulaError("adv/dis require exactly one die")
        keep = 1
        suffix = mode
    elif mode in ("kh", "kl"):
        arg = int(match[4])
        if arg < 1:
            raise DiceFormulaError("keep count must be at least 1")
        keep = min(arg, count)
        suffix = f"{mode}{arg}"
    elif mode in ("dh", "dl"):
        arg = int(match[4])
        if arg < 1:
            raise DiceFormulaError("drop count must be at least 1")
        if arg >= count:
            raise DiceFormulaError("cannot drop all dice")
        keep = count - arg
        suffix = f"{mode}{arg}"
    else:
        keep = count
        suffix = ""
    canonical = f"{count}d{sides}{suffix}"
    return DiceTerm(sign, count, sides, mode, keep, canonical)


def parse(formula: str) -> DiceFormula:
    """Validate before integer conversion, without Unicode case folding."""
    if len(formula) > MAX_FORMULA_LENGTH:
        raise DiceFormulaError("formula must be at most 64 characters")
    if not formula.isascii():
        raise DiceFormulaError("formula must contain only ASCII characters")
    if "\n" in formula or "\r" in formula:
        raise DiceFormulaError("formula must not contain line breaks")
    stripped = formula.strip().lower()
    if not stripped:
        raise DiceFormulaError(
            "expected NdM (or dM), optional khK/klK/dhK/dlK/adv/dis, and optional +/- terms"
        )
    parts = _SPLIT_OPS.split(stripped)
    # parts alternates: [term0, op1, term1, op2, term2, ...]
    if not parts[0]:
        raise DiceFormulaError(
            "expected NdM (or dM), optional khK/klK/dhK/dlK/adv/dis, and optional +/- terms"
        )
    terms: list[DiceTerm] = []
    canonical_parts: list[str] = []
    modifier = 0
    total_rolled = 0

    for idx in range(0, len(parts), 2):
        raw_term = parts[idx]
        op = "+" if idx == 0 else parts[idx - 1]
        sign: Literal[1, -1] = 1 if op == "+" else -1
        if not raw_term:
            raise DiceFormulaError(
                "expected NdM (or dM), optional khK/klK/dhK/dlK/adv/dis, and optional +/- terms"
            )
        if "d" in raw_term:
            term = _parse_die_term(raw_term, sign)
            rolled = 2 if term.mode in ("adv", "dis") else term.count
            total_rolled += rolled
            if total_rolled > MAX_TOTAL_DICE:
                raise DiceFormulaError("total dice count must be at most 100")
            terms.append(term)
            canonical_parts.append(
                term.canonical if idx == 0 else f"{op}{term.canonical}"
            )
        elif _INT_TERM.fullmatch(raw_term):
            if idx == 0:
                raise DiceFormulaError(
                    "formula must start with a dice term such as 1d20 or d20"
                )
            value = int(raw_term)
            if value > MAX_MODIFIER:
                raise DiceFormulaError("modifier magnitude must be at most 1000")
            modifier += sign * value
            if abs(modifier) > MAX_MODIFIER:
                raise DiceFormulaError("modifier magnitude must be at most 1000")
            canonical_parts.append(f"{op}{value}")
        else:
            raise DiceFormulaError(
                "expected NdM (or dM), optional khK/klK/dhK/dlK/adv/dis, and optional +/- terms"
            )

    if not terms:
        raise DiceFormulaError(
            "expected NdM (or dM), optional khK/klK/dhK/dlK/adv/dis, and optional +/- terms"
        )
    first = terms[0]
    return DiceFormula(
        "".join(canonical_parts),
        first.count,
        first.sides,
        first.mode,
        first.keep,
        modifier,
        tuple(terms),
    )


def get_dice_rng() -> DiceRng:
    """FastAPI override seam; production never accepts a client seed."""
    return secrets.SystemRandom()


def roll(formula: str, rng: DiceRng | None = None) -> DiceResult:
    parsed = parse(formula)
    source = get_dice_rng() if rng is None else rng
    all_rolls: list[int] = []
    all_kept: list[int] = []
    for term in parsed.terms:
        count = 2 if term.mode in ("adv", "dis") else term.count
        rolls = [source.randint(1, term.sides) for _ in range(count)]
        if term.mode in ("kh", "dl", "adv"):
            kept = sorted(rolls, reverse=True)[: term.keep]
        elif term.mode in ("kl", "dh", "dis"):
            kept = sorted(rolls)[: term.keep]
        else:
            kept = rolls.copy()
        all_rolls.extend(rolls)
        all_kept.extend(value if term.sign == 1 else -value for value in kept)
    return {
        "formula": parsed.formula,
        "total": sum(all_kept) + parsed.modifier,
        "rolls": all_rolls,
        "kept": all_kept,
        "modifier": parsed.modifier,
    }
