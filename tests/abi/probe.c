/*
 * ABI probe for go-freebsd-pfsync: prints the sizes, offsets and
 * constants the Go code hard-codes, and packed nvlists for the codec's
 * golden comparison. A test oracle only; the library does not use C.
 *
 *   cc -o probe probe.c -lnv && ./probe
 */
#include <sys/param.h>
#include <sys/types.h>
#include <sys/ioctl.h>
#include <sys/nv.h>
#include <sys/socket.h>
#include <sys/sockio.h>

#include <net/if.h>
#include <net/if_pfsync.h>
#include <netinet/in.h>

#include <stddef.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define P(name, v) printf("%s %lu\n", name, (unsigned long)(v))

static void
hex(const char *name, nvlist_t *nvl)
{
	size_t len, i;
	unsigned char *b;

	if (nvlist_error(nvl) != 0) {
		fprintf(stderr, "%s: nvlist error %d\n", name, nvlist_error(nvl));
		exit(1);
	}
	b = nvlist_pack(nvl, &len);
	if (b == NULL) {
		perror("nvlist_pack");
		exit(1);
	}
	printf("nv.%s ", name);
	for (i = 0; i < len; i++)
		printf("%02x", b[i]);
	printf("\n");
	free(b);
	nvlist_destroy(nvl);
}

int
main(void)
{
	struct ifreq ifr;
	struct sockaddr_in sin;
	nvlist_t *nvl, *peer, *e[3];
	bool ba[3] = { true, false, true };
	uint64_t na[3] = { 1, 2, 3 };
	const char *sa[3] = { "a", "", "bc" };
	unsigned char bin[3] = { 0, 1, 2 };

	P("sizeof.ifreq", sizeof(struct ifreq));
	P("offsetof.ifr_cap_nv.buf_length", offsetof(struct ifreq, ifr_cap_nv.buf_length));
	P("offsetof.ifr_cap_nv.length", offsetof(struct ifreq, ifr_cap_nv.length));
	P("offsetof.ifr_cap_nv.buffer", offsetof(struct ifreq, ifr_cap_nv.buffer));
	P("offsetof.ifr_flags", offsetof(struct ifreq, ifr_flags));
	P("offsetof.ifr_flagshigh", offsetof(struct ifreq, ifr_flagshigh));
	P("offsetof.ifr_data", offsetof(struct ifreq, ifr_data));
	P("sizeof.sockaddr_in", sizeof(struct sockaddr_in));
	P("sizeof.sockaddr_in6", sizeof(struct sockaddr_in6));
	P("offsetof.sin6_addr", offsetof(struct sockaddr_in6, sin6_addr));
	P("offsetof.sin6_scope_id", offsetof(struct sockaddr_in6, sin6_scope_id));
	P("offsetof.sin_addr", offsetof(struct sockaddr_in, sin_addr));
	P("AF_INET", AF_INET);
	P("AF_INET6", AF_INET6);
	P("IFNAMSIZ", IFNAMSIZ);
	P("IFF_UP", IFF_UP);
	P("IFR_CAP_NV_MAXBUFSIZE", IFR_CAP_NV_MAXBUFSIZE);
	P("SIOCSETPFSYNCNV", SIOCSETPFSYNCNV);
	P("SIOCGETPFSYNCNV", SIOCGETPFSYNCNV);
	P("SIOCIFCREATE2", SIOCIFCREATE2);
	P("SIOCIFDESTROY", SIOCIFDESTROY);
	P("SIOCGIFFLAGS", SIOCGIFFLAGS);
	P("SIOCSIFFLAGS", SIOCSIFFLAGS);
	P("PFSYNCF_OK", PFSYNCF_OK);
	P("PFSYNCF_DEFER", PFSYNCF_DEFER);
	P("PFSYNC_MSG_VERSION_DEFAULT", PFSYNC_MSG_VERSION_DEFAULT);
	P("PFSYNC_ACT_MAX", PFSYNC_ACT_MAX);
	P("sizeof.pfsyncstats", sizeof(struct pfsyncstats));
	P("INADDR_PFSYNC_GROUP", INADDR_PFSYNC_GROUP);
	(void)ifr;

	/* The configuration ifconfig writes. */
	memset(&sin, 0, sizeof(sin));
	sin.sin_len = sizeof(sin);
	sin.sin_family = AF_INET;
	sin.sin_addr.s_addr = htonl(0xac106402); /* 172.16.100.2 */
	peer = nvlist_create(0);
	nvlist_add_number(peer, "af", AF_INET);
	nvlist_add_binary(peer, "address", &sin, sizeof(sin));
	nvl = nvlist_create(0);
	nvlist_add_string(nvl, "syncdev", "vlan100");
	nvlist_add_number(nvl, "maxupdates", 64);
	nvlist_add_number(nvl, "flags", PFSYNCF_DEFER);
	nvlist_add_number(nvl, "version", 1400);
	nvlist_add_nvlist(nvl, "syncpeer", peer);
	nvlist_destroy(peer);
	hex("config", nvl);

	/* Every type the codec supports. */
	e[0] = nvlist_create(0);
	nvlist_add_number(e[0], "i", 1);
	e[1] = nvlist_create(0);
	nvlist_add_string(e[1], "j", "x");
	e[2] = nvlist_create(0);
	peer = nvlist_create(0);
	nvlist_add_number(peer, "y", 2);
	nvlist_add_nvlist(e[2], "x", peer);
	nvlist_destroy(peer);
	nvl = nvlist_create(0);
	nvlist_add_null(nvl, "null");
	nvlist_add_bool(nvl, "t", true);
	nvlist_add_bool(nvl, "f", false);
	nvlist_add_number(nvl, "n", 0x0102030405060708ULL);
	nvlist_add_string(nvl, "empty", "");
	nvlist_add_binary(nvl, "bin", bin, sizeof(bin));
	nvlist_add_bool_array(nvl, "ba", ba, 3);
	nvlist_add_number_array(nvl, "na", na, 3);
	nvlist_add_string_array(nvl, "sa", sa, 3);
	nvlist_add_nvlist_array(nvl, "la", (const nvlist_t * const *)e, 3);
	nvlist_add_number(nvl, "after", 9);
	nvlist_destroy(e[0]);
	nvlist_destroy(e[1]);
	nvlist_destroy(e[2]);
	hex("types", nvl);
	return (0);
}
