//go:build !purego && !race

#include "textflag.h"

// Skip 16 start positions at a time. A possible match requires an '&'
// and the last two bytes of the pattern at the expected distance. Stop
// also at '%' or '+' so Go can check escaped keys in their original order.
// func skipQueryBlocks(raw string, n int, prev, last byte) int
TEXT ·skipQueryBlocks(SB), NOSPLIT, $0-40
	MOVD raw_base+0(FP), R0
	MOVD raw_len+8(FP), R1
	MOVD n+16(FP), R2
	MOVBU prev+24(FP), R3
	MOVBU last+25(FP), R4
	VMOVI $38, V0.B16 // &
	VMOV R3, V1.B16
	VMOV R4, V2.B16
	VMOVI $37, V11.B16 // %
	VMOVI $43, V12.B16 // +
	SUB R2, R1 // Number of starts for which even the last load is in bounds.
	MOVD R0, R5
	ADD R2, R0, R6
	SUB $1, R6, R7
loop:
	CMP $16, R1
	BLT done
	VLD1 (R5), [V3.B16]
	VLD1 (R7), [V4.B16]
	VLD1 (R6), [V5.B16]
	VCMEQ V3.B16, V0.B16, V6.B16
	VCMEQ V4.B16, V1.B16, V7.B16
	VCMEQ V5.B16, V2.B16, V8.B16
	VCMEQ V3.B16, V11.B16, V13.B16
	VCMEQ V3.B16, V12.B16, V14.B16
	VAND V6.B16, V7.B16, V9.B16
	VORR V13.B16, V14.B16, V15.B16
	VAND V9.B16, V8.B16, V9.B16
	VORR V15.B16, V9.B16, V9.B16
	VADDP V9.D2, V9.D2, V10.D2
	VMOV V10.D[0], R8
	CBNZ R8, done
	ADD $16, R5
	ADD $16, R6
	ADD $16, R7
	SUB $16, R1
	B loop
done:
	SUB R0, R5, R0
	MOVD R0, ret+32(FP)
	RET
