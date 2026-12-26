{
  description = "Sweeparr reproducible development environment and linters";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.11";
  };

  outputs =
    { nixpkgs, ... }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      forAllSystems = nixpkgs.lib.genAttrs systems;
      mkPkgs =
        system:
        import nixpkgs {
          inherit system;
        };
    in
    {
      formatter = forAllSystems (
        system:
        let
          pkgs = mkPkgs system;
        in
        pkgs.writeShellApplication {
          name = "sweeparr-fmt";
          runtimeInputs = [
            pkgs.treefmt
            pkgs.go
            pkgs.ruff
            pkgs.shfmt
            pkgs.nixfmt
            pkgs.taplo
          ];
          text = ''
            exec treefmt "$@"
          '';
        }
      );

      devShells = forAllSystems (
        system:
        let
          pkgs = mkPkgs system;
        in
        {
          default = pkgs.mkShell {
            packages = [
              pkgs.go
              pkgs.golangci-lint
              pkgs.nodejs
              pkgs.biome
              pkgs.rclone
              pkgs.treefmt
              pkgs.nixfmt
              (pkgs.python3.withPackages (ps: [ ps.pyyaml ]))
              pkgs.ruff
              pkgs.mypy
              pkgs.shellcheck
              pkgs.shfmt
              pkgs.yamllint
              pkgs.jq
              pkgs.taplo
              pkgs.markdownlint-cli2
              pkgs.typos
              pkgs.gitleaks
              pkgs.chromium
              pkgs.ffmpeg-headless
            ];
            shellHook = ''
              export SWEEPARR_DEVSHELL=1
              export PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1
              export PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH="${pkgs.chromium}/bin/chromium"
              if [ -d .git ] && [ "$(git config --local --get core.hooksPath 2>/dev/null || true)" != ".githooks" ]; then
                git config --local core.hooksPath .githooks
              fi
            '';
          };
        }
      );
    };
}
