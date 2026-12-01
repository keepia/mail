/* Fixture-only build configuration for the independently pinned C reference.
 * Supported native CI architectures are little-endian amd64 and arm64. */
#define HAVE_STRCASECMP 1
#define HAVE_STRNCASECMP 1
#define HAVE_SYS_TYPES_H 1
#define HAVE_SYS_TIME_H 1
#define HAVE_TIME_H 1
#define SIZEOF_UNSIGNED_LONG __SIZEOF_LONG__
#if __BYTE_ORDER__ == __ORDER_BIG_ENDIAN__
#define HAVE_BIG_ENDIAN 1
#endif
