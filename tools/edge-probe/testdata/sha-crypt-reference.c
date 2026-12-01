/* Test-vector generator only, never linked into the product or its images.
 * Verified libxcrypt 4.4.38 private core ABI, upstream commit
 * 55ea777e8d567e5e86ffac917c28815ac54cc341:
 * lib/crypt-sha256.c:84 and lib/crypt-sha512.c:85.
 * Link ONLY against the recorded installed libcrypt.a; see ../README.md.
 * The public crypt API's 512-byte buffer admission is intentionally not used
 * when deriving independent 1024-byte SHA-crypt algorithm vectors.
 */
#include <errno.h>
#include <stddef.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

extern void _crypt_crypt_sha256crypt_rn(const char *, size_t, const char *, size_t,
                                      uint8_t *, size_t, void *, size_t);
extern void _crypt_crypt_sha512crypt_rn(const char *, size_t, const char *, size_t,
                                      uint8_t *, size_t, void *, size_t);

int main(int argc, char **argv) {
    if (argc != 6) return 2;
    unsigned long length = strtoul(argv[2], NULL, 10);
    unsigned long rounds = strtoul(argv[4], NULL, 10);
    if ((strcmp(argv[1], "5") && strcmp(argv[1], "6")) || length < 1 ||
        length > 1024 || strlen(argv[3]) > 16 ||
        (rounds != 0 && (rounds < 1000 || rounds > 500000)) ||
        (strcmp(argv[5], "a") && strcmp(argv[5], "b"))) return 2;
    char phrase[1025], setting[128];
    memset(phrase, 'a', length);
    phrase[length - 1] = argv[5][0];
    phrase[length] = '\0';
    if (rounds == 0)
        snprintf(setting, sizeof setting, "$%s$%s$", argv[1], argv[3]);
    else
        snprintf(setting, sizeof setting, "$%s$rounds=%lu$%s$", argv[1], rounds, argv[3]);
    uint8_t output[384] = {0};
    union { max_align_t alignment; uint8_t bytes[65536]; } scratch;
    memset(&scratch, 0, sizeof scratch);
    errno = 0;
    if (argv[1][0] == '5')
        _crypt_crypt_sha256crypt_rn(phrase, length, setting, strlen(setting),
                                  output, sizeof output, &scratch, sizeof scratch);
    else
        _crypt_crypt_sha512crypt_rn(phrase, length, setting, strlen(setting),
                                  output, sizeof output, &scratch, sizeof scratch);
    if (errno != 0 || output[0] != '$') return 1;
    puts((const char *)output);
    return 0;
}
