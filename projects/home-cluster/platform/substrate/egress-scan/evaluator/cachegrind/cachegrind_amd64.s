#include "textflag.h"

// func request(args *[6]uint64)
// The rotations add up to 128 bits and the exchange has one operand, so a CPU
// does nothing. Valgrind reads this sequence as a client request.
TEXT ·request(SB), NOSPLIT, $0-8
	MOVQ args+0(FP), AX
	XORL DX, DX
	ROLQ $3, DI
	ROLQ $13, DI
	ROLQ $61, DI
	ROLQ $51, DI
	XCHGQ BX, BX
	RET
