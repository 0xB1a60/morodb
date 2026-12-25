package jsonscan

import "golang.org/x/sys/cpu"

// AVX2 and the rest are in Intel processors since 2013, and in AMD processors since 2015
var hasBlocks = cpu.X86.HasAVX2 && cpu.X86.HasBMI1 && cpu.X86.HasPOPCNT && cpu.X86.HasPCLMULQDQ
