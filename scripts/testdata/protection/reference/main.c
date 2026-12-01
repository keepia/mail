/* Fixture driver only; never a production daemon or library. */
#include "srs2.h"

int main(int argc, char **argv) {
    if (argc < 5 || argc > 6) return 2;
    srs_t *s = srs_new();
    srs_set_hashlength(s, 12);
    srs_set_hashmin(s, 12);
    s->faketime = (time_t)strtoll(argv[2], NULL, 10);
    srs_add_secret(s, argv[3]); /* Public synthetic fixture key only. */
    char result[4096];
    int rc;
    if (!strcmp(argv[1], "forward") && argc == 6)
        rc = srs_forward(s, result, sizeof(result), argv[4], argv[5]);
    else if (!strcmp(argv[1], "reverse") && argc == 5)
        rc = srs_reverse(s, result, sizeof(result), argv[4]);
    else { srs_free(s); return 2; }
    printf("%d\t%s\n", rc, rc == SRS_SUCCESS ? result : srs_strerror(rc));
    srs_free(s);
    return rc == SRS_SUCCESS ? 0 : 1;
}
