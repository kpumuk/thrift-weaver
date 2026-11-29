include "shared.thrift" // shared types
include "base.thrift" # base types

namespace go demo /* go package */

// Constants used by the client
const i32 MAX_RETRIES = 3 // retries before giving up
const i32 TIMEOUT_MS = 500 # per attempt

const string NAME = "demo" /* display name */ // and a second comment

typedef i64 UserId // opaque user id
typedef string Email

/** Marker type. */
struct A {} // marker type

struct B {
  1: i32 id, // member comment
} # closes B

// Above C, after a blank line
struct C {}

/* shares a line with D */ struct D {}

exception E {} // last declaration
