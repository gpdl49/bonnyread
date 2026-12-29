import json
from pathlib import Path
import subprocess
import tempfile
import unittest


SCRIPT = Path(__file__).resolve().with_name("preflight-kubernetes-rehearsal")
NAMESPACE = "bonnyread-rehearsal-ci"
STORAGE_CLASS = "example.local-rwo"
IMAGE = "ghcr.io/gpdl49/bonnyread@sha256:" + "a" * 64
INPUTS = {"namespace": NAMESPACE, "storage-class": STORAGE_CLASS, "image": IMAGE}


def preflight(*extra, **overrides):
    command = [str(SCRIPT)]
    for option, value in (INPUTS | overrides).items():
        command.extend((f"--{option}", value))
    return subprocess.run([*command, *extra], capture_output=True, text=True, timeout=10)


class KubernetesRehearsalTest(unittest.TestCase):
    def setUp(self):
        result = preflight()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.rendered = result.stdout
        rendered = json.loads(self.rendered)
        self.assertEqual((rendered["apiVersion"], rendered["kind"]), ("v1", "List"))
        self.items = rendered["items"]
        self.resources = {item["kind"]: item for item in self.items}

    def assert_rejected(self, result, message):
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertEqual(result.stdout, "")
        self.assertIn(message, result.stderr)

    def test_render_is_deterministic_and_check_accepts_equivalent_json(self):
        self.assertEqual(preflight().stdout, self.rendered)
        with tempfile.TemporaryDirectory() as directory:
            candidate = Path(directory) / "render.json"
            candidate.write_text(json.dumps(json.loads(self.rendered), sort_keys=True))
            result = preflight("--check", str(candidate))
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_namespace_network_and_storage_are_isolated(self):
        self.assertCountEqual(
            [item["kind"] for item in self.items],
            ["Namespace", "NetworkPolicy", "PersistentVolumeClaim", "Deployment"],
        )
        metadata = self.resources["Namespace"]["metadata"]
        self.assertEqual(metadata["name"], NAMESPACE)
        self.assertEqual(metadata["labels"]["pod-security.kubernetes.io/enforce"], "restricted")
        for resource in self.items:
            if resource["kind"] != "Namespace":
                self.assertEqual(resource["metadata"]["namespace"], NAMESPACE)

        policy = self.resources["NetworkPolicy"]["spec"]
        self.assertEqual(policy["podSelector"], {})
        self.assertCountEqual(policy["policyTypes"], ["Ingress", "Egress"])
        self.assertFalse(policy.get("ingress"))
        self.assertFalse(policy.get("egress"))

        claim = self.resources["PersistentVolumeClaim"]
        self.assertEqual(claim["spec"]["accessModes"], ["ReadWriteOnce"])
        self.assertEqual(claim["spec"]["volumeMode"], "Filesystem")
        self.assertEqual(claim["spec"]["storageClassName"], STORAGE_CLASS)
        for field in ("volumeName", "selector", "dataSource", "dataSourceRef"):
            self.assertNotIn(field, claim["spec"])

        deployment = self.resources["Deployment"]["spec"]
        self.assertEqual(deployment["replicas"], 1)
        self.assertEqual(deployment["strategy"]["type"], "Recreate")
        pod = deployment["template"]["spec"]
        self.assertIs(pod["automountServiceAccountToken"], False)
        for host_access in ("hostNetwork", "hostPID", "hostIPC"):
            self.assertFalse(pod.get(host_access))
        volumes = {volume["name"]: volume for volume in pod["volumes"]}
        self.assertCountEqual(volumes, ["state", "downloads", "library", "tv", "tmp", "bootstrap"])
        self.assertEqual(volumes["state"]["persistentVolumeClaim"]["claimName"], claim["metadata"]["name"])
        for name in ("downloads", "library", "tv", "tmp"):
            self.assertEqual(set(volumes[name]), {"name", "emptyDir"})
        self.assertTrue(all("hostPath" not in volume for volume in pod["volumes"]))

    def test_probe_paths_images_and_bootstrap_references(self):
        pod = self.resources["Deployment"]["spec"]["template"]["spec"]
        containers = {container["name"]: container for container in pod["containers"]}
        self.assertCountEqual(containers, ["bonnyread", "fixture"])
        for container in containers.values():
            self.assertEqual(container["image"], IMAGE)
        app = containers["bonnyread"]
        self.assertIn({"name": "http", "containerPort": 7979}, app["ports"])
        self.assertTrue(all("hostPort" not in port for port in app["ports"]))
        for probe, path in (
            ("startupProbe", "/livez"), ("livenessProbe", "/livez"), ("readinessProbe", "/readyz")
        ):
            with self.subTest(probe=probe):
                self.assertEqual(app[probe]["httpGet"], {"path": path, "port": "http"})
        env = {entry["name"]: entry["value"] for entry in app["env"]}
        mounts = {mount["name"]: mount["mountPath"] for mount in app["volumeMounts"]}
        for variable, volume in (
            ("BONNYREAD_STATE_DIR", "state"), ("BONNYREAD_DOWNLOAD_DIR", "downloads"),
            ("BONNYREAD_LIBRARY_DIR", "library"), ("BONNYREAD_TV_LIBRARY_DIR", "tv"),
        ):
            self.assertEqual(env[variable], mounts[volume])
        self.assertEqual(len(set(mounts.values())), len(mounts))
        self.assertEqual(env["BONNYREAD_BOOTSTRAP_OWNER_PASSWORD_FILE"], mounts["bootstrap"] + "/owner-password")
        bootstrap = next(volume["secret"] for volume in pod["volumes"] if volume["name"] == "bootstrap")
        self.assertEqual(bootstrap["secretName"], "bonnyread-bootstrap")
        self.assertIn({"key": "owner-password", "path": "owner-password"}, bootstrap["items"])

    def test_invalid_render_inputs(self):
        for option, value, message in (
            ("namespace", "default", "namespace must be a DNS label"),
            ("storage-class", "", "storage class must be an explicit DNS subdomain"),
            ("image", "ghcr.io/gpdl49/bonnyread:latest", "pinned by SHA-256 digest"),
        ):
            with self.subTest(option=option):
                self.assert_rejected(preflight(**{option: value}), message)

    def test_check_rejects_unsafe_edits(self):
        cases = (
            ("Deployment", ("spec", "replicas"), 2),
            ("Deployment", ("spec", "template", "spec", "volumes", 0, "persistentVolumeClaim", "claimName"), "shared"),
            ("Deployment", ("spec", "template", "spec", "containers", 0, "readinessProbe", "httpGet", "path"), "/livez"),
            ("Deployment", ("spec", "template", "spec", "containers", 1, "image"), IMAGE[:-1] + "b"),
            ("Deployment", ("spec", "template", "spec", "volumes", 5, "secret", "secretName"), "shared-bootstrap"),
            ("NetworkPolicy", ("spec", "egress"), [{}]),
        )
        with tempfile.TemporaryDirectory() as directory:
            candidate = Path(directory) / "render.json"
            for kind, path, value in cases:
                with self.subTest(kind=kind, path=path):
                    edited = json.loads(self.rendered)
                    field = next(item for item in edited["items"] if item["kind"] == kind)
                    for component in path[:-1]:
                        field = field[component]
                    field[path[-1]] = value
                    candidate.write_text(json.dumps(edited))
                    self.assert_rejected(preflight("--check", str(candidate)), "differs from the isolated rehearsal profile")

    def test_check_rejects_invalid_json_and_duplicate_keys(self):
        with tempfile.TemporaryDirectory() as directory:
            candidate = Path(directory) / "render.json"
            for contents, message in (
                ('{"items":', "Expecting value"),
                ('{"kind":"List","kind":"Deployment"}', "duplicate JSON key"),
                (json.dumps(self.items), "differs from the isolated rehearsal profile"),
            ):
                with self.subTest(message=message):
                    candidate.write_text(contents)
                    self.assert_rejected(preflight("--check", str(candidate)), message)


if __name__ == "__main__":
    unittest.main()
