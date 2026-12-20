import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { I18nextProvider } from "react-i18next";
import i18n from "../i18n";
import { LocaleFormatProvider } from "../utils/format";
import { ArrAvailabilityBadge, ArrScoreBadge } from "../components/ArrScoreBadge";

function wrap(ui: React.ReactNode) {
  return (
    <I18nextProvider i18n={i18n}>
      <LocaleFormatProvider numberLocale="en-US" dateLocale="en-US" timeFormat="24h">
        {ui}
      </LocaleFormatProvider>
    </I18nextProvider>
  );
}

describe("ArrScoreBadge & ArrAvailabilityBadge", () => {
  it("renders Present and Cutoff Met with score and cutoff", () => {
    render(
      wrap(
        <>
          <ArrAvailabilityBadge hasFile={true} inQueue={false} monitored={true} />
          <ArrScoreBadge
            info={{
              instance_name: "Radarr",
              instance_kind: "radarr",
              has_file: true,
              custom_format_score: 1850,
              cutoff_format_score: 1500,
              cutoff_met: true,
              upgrade_allowed: true,
              custom_formats: ["DV HDR10"],
            }}
          />
        </>,
      ),
    );
    expect(screen.getByText("Present")).toBeInTheDocument();
    expect(screen.getByText("Cutoff Met")).toBeInTheDocument();
    expect(screen.getByText("1,850 / 1,500")).toBeInTheDocument();
  });

  it("renders Missing and Cutoff Unmet states", () => {
    render(
      wrap(
        <>
          <ArrAvailabilityBadge hasFile={false} monitored={true} released={false} />
          <ArrScoreBadge
            info={{
              instance_name: "Sonarr",
              instance_kind: "sonarr",
              has_file: true,
              custom_format_score: 400,
              cutoff_format_score: 1200,
              cutoff_met: false,
              upgrade_allowed: true,
            }}
          />
        </>,
      ),
    );
    expect(screen.getByText("Missing")).toBeInTheDocument();
    expect(screen.getByText("Unreleased")).toBeInTheDocument();
    expect(screen.getByText("Cutoff Unmet")).toBeInTheDocument();
    expect(screen.getByText("400 / 1,200")).toBeInTheDocument();
  });
});
