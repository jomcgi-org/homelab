// The libclang wheel has no compiler headers. bindgen reads the Envoy ABI
// header, which needs only these types, so the build uses no system header.
#pragma once
typedef __SIZE_TYPE__ size_t;
typedef __PTRDIFF_TYPE__ ptrdiff_t;
#define NULL ((void *)0)
