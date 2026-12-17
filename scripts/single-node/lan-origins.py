#!/usr/bin/env python3
"""Print the initial HTTPS origins for one trusted workstation address."""
import argparse
import ipaddress
import json
import subprocess


PRIVATE = tuple(map(ipaddress.ip_network, ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")))


def choose(interfaces, routes, explicit):
    addresses = {(link["ifname"], addr["local"])
                 for link in interfaces if "UP" in link["flags"]
                 for addr in link.get("addr_info", []) if addr["scope"] == "global"}
    if explicit:
        ips = {ip for _, ip in addresses if ip == explicit}
    else:
        best = min((r.get("metric", 0) for r in routes), default=None)
        primary = [r for r in routes if r.get("metric", 0) == best]
        if len(primary) != 1 or not primary[0].get("dev"):
            raise SystemExit("Unclear default interface; specify --ip with a trusted local private IPv4.")
        route = primary[0]
        ips = {ip for dev, ip in addresses if dev == route["dev"] and route.get("prefsrc", ip) == ip}
    if len(ips) != 1 or not any(ipaddress.ip_address(next(iter(ips))) in network for network in PRIVATE):
        raise SystemExit("Expected one active RFC1918 address; specify --ip with a trusted local private IPv4.")
    return ips.pop()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--ip", help="Use this workstation's explicit private IPv4 instead of its default route.")
    args = parser.parse_args()
    links = json.loads(subprocess.check_output(["ip", "-j", "-4", "address", "show"]))
    defaults = json.loads(subprocess.check_output(["ip", "-j", "-4", "route", "show", "default"]))
    host = choose(links, defaults, args.ip)
    print(f"https://127.0.0.1:18899,https://localhost:18899,https://{host}:18899")
