#include "textflag.h"

// MASK sets bit n of r if byte n of the block in V0 to V3 is equal to the bytes of k. V24 has one bit for each byte.
#define MASK(k, r) \
	VCMEQ k.B16, V0.B16, V4.B16 \
	VCMEQ k.B16, V1.B16, V5.B16 \
	VCMEQ k.B16, V2.B16, V6.B16 \
	VCMEQ k.B16, V3.B16, V7.B16 \
	VAND V24.B16, V4.B16, V4.B16 \
	VAND V24.B16, V5.B16, V5.B16 \
	VAND V24.B16, V6.B16, V6.B16 \
	VAND V24.B16, V7.B16, V7.B16 \
	VADDP V5.B16, V4.B16, V4.B16 \
	VADDP V7.B16, V6.B16, V6.B16 \
	VADDP V6.B16, V4.B16, V4.B16 \
	VADDP V4.B16, V4.B16, V4.B16 \
	VMOV V4.D[0], r

// COUNT sets r to the number of bits in s
#define COUNT(s, r) \
	FMOVD s, F4 \
	VCNT V4.B8, V4.B8 \
	VUADDLV V4.B8, V4 \
	FMOVD F4, r

// ESCAPES removes the escaped quotes from R10, with the backslashes in R9 and the state in R6.
// A backslash escapes the next byte, unless it is escaped itself.
#define ESCAPES \
	BIC R6, R9, R9 \
	ORR R9<<1, R6, R11 \
	MOVD $0x5555555555555555, R12 \
	BIC R12, R9, R13 \
	BIC R11, R13, R13 \
	ADDS R9, R13, R13 \
	CSET HS, R6 \
	EOR R13<<1, R12, R13 \
	AND R11, R13, R13 \
	BIC R13, R10, R10

// func skipBlocks(p *byte, n int, opening byte, closing byte, depth int, inString uint64, escape uint64) (int, int, uint64, uint64)
TEXT ·skipBlocks(SB), NOSPLIT, $0-80
	MOVD p+0(FP), R0
	MOVD n+8(FP), R1
	MOVBU opening+16(FP), R2
	MOVBU closing+17(FP), R3
	MOVD depth+24(FP), R4
	MOVD inString+32(FP), R5
	MOVD escape+40(FP), R6
	VDUP R2, V20.B16
	VDUP R3, V21.B16
	MOVD $0x22, R9
	VDUP R9, V22.B16
	MOVD $0x5c, R9
	VDUP R9, V23.B16
	MOVD $0x8040201008040201, R9
	VDUP R9, V24.D2
	MOVD $0, R7
loop:
	VLD1.P 64(R0), [V0.B16, V1.B16, V2.B16, V3.B16]
	MASK(V23, R9)
	MASK(V22, R10)
	ORR R9, R6, R11
	CBNZ R11, escapes
quotes:
	CBZ R10, noquotes
	// the xor of all quotes before a byte tells whether it is inside a string
	EOR R10<<1, R10, R10
	EOR R10<<2, R10, R10
	EOR R10<<4, R10, R10
	EOR R10<<8, R10, R10
	EOR R10<<16, R10, R10
	EOR R10<<32, R10, R10
	EOR R5, R10, R10
	ASR $63, R10, R5
brackets:
	MASK(V20, R11)
	MASK(V21, R12)
	BIC R10, R11, R11
	BIC R10, R12, R12
	// closers whose previous bracket is not an opener
	ORR R11, R12, R13
	LSL $1, R11, R14
	SUB $1, R14, R14
	SUB R13, R14, R14
	BIC R14, R12, R14
	CBZ R14, count
	COUNT(R14, R14)
	CMP R4, R14
	BGE find
count:
	COUNT(R11, R13)
	COUNT(R12, R15)
	ADD R13, R4, R4
	SUB R15, R4, R4
next:
	ADD $64, R7, R7
	CMP R1, R7
	BLT loop
	MOVD $-1, R9
	MOVD R9, ret+48(FP)
	MOVD R4, ret1+56(FP)
	MOVD R5, ret2+64(FP)
	MOVD R6, ret3+72(FP)
	RET
noquotes:
	CBNZ R5, next
	B brackets
escapes:
	ESCAPES
	B quotes
find:
	MOVD R12, R13
	MOVD $1, R15
findloop:
	NEG R13, R14
	AND R13, R14, R14
	SUB $1, R14, R14
	AND R11, R14, R14
	COUNT(R14, R14)
	ADD R4, R14, R14
	CMP R15, R14
	BEQ found
	ADD $1, R15, R15
	SUB $1, R13, R14
	ANDS R14, R13, R13
	BNE findloop
	B count
found:
	RBIT R13, R13
	CLZ R13, R13
	ADD R7, R13, R13
	ADD $1, R13, R13
	MOVD R13, ret+48(FP)
	MOVD ZR, ret1+56(FP)
	MOVD ZR, ret2+64(FP)
	MOVD ZR, ret3+72(FP)
	RET

// func quoteBlocks(p *byte, n int, escape uint64) (int, uint64, uint64)
TEXT ·quoteBlocks(SB), NOSPLIT, $0-48
	MOVD p+0(FP), R0
	MOVD n+8(FP), R1
	MOVD escape+16(FP), R6
	MOVD $0x22, R9
	VDUP R9, V22.B16
	MOVD $0x5c, R9
	VDUP R9, V23.B16
	MOVD $0x8040201008040201, R9
	VDUP R9, V24.D2
	MOVD $0, R7
	MOVD $0, R8
loop:
	VLD1.P 64(R0), [V0.B16, V1.B16, V2.B16, V3.B16]
	MASK(V23, R9)
	MASK(V22, R10)
	MOVD R9, R14
	ORR R9, R6, R11
	CBZ R11, quotes
	ESCAPES
quotes:
	CBNZ R10, found
	ORR R14, R8, R8
	ADD $64, R7, R7
	CMP R1, R7
	BLT loop
	MOVD $-1, R9
	MOVD R9, ret+24(FP)
	MOVD R6, ret1+32(FP)
	MOVD R8, ret2+40(FP)
	RET
found:
	// only the backslashes before the quote
	NEG R10, R11
	AND R10, R11, R11
	SUB $1, R11, R11
	AND R11, R14, R14
	ORR R14, R8, R8
	RBIT R10, R10
	CLZ R10, R10
	ADD R7, R10, R10
	ADD $1, R10, R10
	MOVD R10, ret+24(FP)
	MOVD ZR, ret1+32(FP)
	MOVD R8, ret2+40(FP)
	RET
