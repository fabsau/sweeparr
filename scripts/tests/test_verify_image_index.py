import copy
import importlib.util
import pathlib
import typing
import unittest

spec = importlib.util.spec_from_file_location(
    "image_index", pathlib.Path(__file__).parents[1] / "verify-image-index.py"
)
assert spec is not None and spec.loader is not None
image_index = importlib.util.module_from_spec(spec)
spec.loader.exec_module(image_index)


class ImageIndexTest(unittest.TestCase):
    index: dict[str, typing.Any]

    def setUp(self) -> None:
        self.index = {
            "manifests": [{"platform": {"os": "linux", "architecture": arch}} for arch in ["amd64", "arm64"]],
            "annotations": {
                "org.opencontainers.image." + key: value
                for key, value in {
                    "title": "Sweeparr",
                    "version": "0.9.4-dev.1",
                    "source": "https://github.com/fabsau/sweeparr",
                    "url": "https://github.com/fabsau/sweeparr",
                    "documentation": "https://github.com/fabsau/sweeparr#readme",
                    "licenses": "MIT",
                    "description": "Sweeparr media analysis and verified transfers",
                }.items()
            },
        }

    def test_two_runnable_architectures(self):
        image_index.verify(self.index, "0.9.4-dev.1")

    def test_attestation_platform_is_rejected(self):
        self.index["manifests"].append({"platform": {"os": "unknown", "architecture": "unknown"}})
        with self.assertRaises(ValueError):
            image_index.verify(self.index, "0.9.4-dev.1")

    def test_wrong_version_and_missing_branding_are_rejected(self):
        with self.assertRaises(ValueError):
            image_index.verify(self.index, "0.9.4")
        for key in list(self.index["annotations"]):
            index = copy.deepcopy(self.index)
            del index["annotations"][key]
            with self.assertRaises(ValueError):
                image_index.verify(index, "0.9.4-dev.1")
