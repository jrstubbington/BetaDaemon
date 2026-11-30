#!/usr/bin/env python3
"""Generate publication-ready SVG and PNG figures from papers/stimulant_pk_benchmark.json."""

import json
import os
import numpy as np
import matplotlib
matplotlib.use("Agg")
import matplotlib.pyplot as plt

JSON_PATH = os.path.join(os.path.dirname(__file__), "stimulant_pk_benchmark.json")
OUT_DIR = os.path.dirname(__file__)

plt.rcParams.update({
    "font.family": "sans-serif",
    "font.sans-serif": ["DejaVu Sans", "Arial", "Helvetica"],
    "font.size": 9.2,
    "axes.titlesize": 10.0,
    "axes.titleweight": "bold",
    "axes.labelsize": 9.2,
    "xtick.labelsize": 8.2,
    "ytick.labelsize": 8.2,
    "legend.fontsize": 8.0,
    "axes.spines.top": False,
    "axes.spines.right": False,
    "axes.linewidth": 0.8,
    "grid.alpha": 0.25,
    "grid.linestyle": "--",
})

COL_ACTUAL = "#111827"
COL_DM = "#D55E00"
COL_OFF = "#0072B2"
COL_ON = "#009E73"
COL_ENKF = "#7B3294"
COL_HYPO = "#B91C1C"


def save_both(fig, stem):
    svg_path = os.path.join(OUT_DIR, f"{stem}.svg")
    png_path = os.path.join(OUT_DIR, f"{stem}.png")
    fig.savefig(svg_path, format="svg", bbox_inches="tight")
    fig.savefig(png_path, format="png", dpi=300, bbox_inches="tight")
    plt.close(fig)
    print(f"Saved {svg_path} and {png_path}")


def make_fig1(data):
    pk = data["reference_pk_curve"]
    t_hr = np.array([p["hours_post_dose"] for p in pk])
    q_ir = np.array([p["symp_gut_ir_mg"] for p in pk])
    q_xr = np.array([p["symp_gut_xr_mg"] for p in pk])
    plasma = np.array([p["symp_plasma_mg"] for p in pk])
    sigma = np.array([p["sigma"] for p in pk])
    boost = np.array([p["symp_egp_boost"] for p in pk])
    g_symp = data["selected_g_symp"]

    peak_idx = int(np.argmax(plasma))
    p10 = min(range(len(t_hr)), key=lambda i: abs(t_hr[i] - 10.0))
    p16 = min(range(len(t_hr)), key=lambda i: abs(t_hr[i] - 16.0))

    fig, (ax1, ax2) = plt.subplots(2, 1, figsize=(7.8, 5.8), sharex=True)

    # Panel A
    ax1.axvspan(10.0, 16.0, color="#F3F4F6", alpha=0.95, zorder=0, label="Evening window (18:00–24:00 local)")
    ax1.axvline(4.0, color="#6B7280", linestyle=":", linewidth=1.1, zorder=1)
    ax1.plot(t_hr, q_ir, color="#56B4E9", linewidth=1.6, linestyle="--", label=r"Immediate-release gut depot $Q_{\mathrm{IR}}(t)$")
    ax1.plot(t_hr, q_xr, color="#E69F00", linewidth=1.6, linestyle="-.", label=r"Delayed-release gut depot $Q_{\mathrm{XR}}(t)$")
    ax1.plot(t_hr, plasma, color=COL_ON, linewidth=2.2, label=r"Plasma mass equivalent $A_{\mathrm{plasma}}(t)$")

    ax1.annotate(
        r"XR bead release ($\tau_{\mathrm{XR}}=240$ min)",
        xy=(4.0, 9.8), xytext=(4.5, 6.2),
        arrowprops=dict(arrowstyle="->", color="#4B5563", lw=0.9),
        fontsize=8.0, color="#374151"
    )
    ax1.annotate(
        f"Peak: {plasma[peak_idx]:.2f} mg\nat {t_hr[peak_idx]:.1f} h (15:00 local)",
        xy=(t_hr[peak_idx], plasma[peak_idx]),
        xytext=(5.2, 16.0),
        arrowprops=dict(arrowstyle="->", color=COL_ON, lw=0.9),
        fontsize=8.0, color="#065F46", fontweight="bold"
    )

    ax1.set_ylabel("Compartment Mass (mg)")
    ax1.set_ylim(-0.4, 18.2)
    ax1.grid(True)
    ax1.legend(loc="upper right", frameon=True, framealpha=0.94, edgecolor="#E5E7EB")
    ax1.set_title("A. Dual-Pulse XR Amphetamine Pharmacokinetics (20 mg Dose, 08:00 Local)", loc="left", pad=8, fontsize=9.6)

    # Panel B
    ax2.axvspan(10.0, 16.0, color="#F3F4F6", alpha=0.95, zorder=0)
    ax2_r = ax2.twinx()
    ax2_r.spines["top"].set_visible(False)

    l1, = ax2.plot(t_hr, sigma, color=COL_OFF, linewidth=2.4, label=r"Normalized sympathetic tone $\sigma(t)$ (left axis)")
    l2, = ax2_r.plot(t_hr, boost, color=COL_DM, linewidth=1.8, linestyle="--",
                     label=rf"Glycogenolysis multiplier $M_{{\mathrm{{symp}}}}(t)$ ($G_{{\mathrm{{symp}}}}={g_symp:.2f}$, right axis)")
    l3, = ax2_r.plot(t_hr, np.ones_like(t_hr), color="#9CA3AF", linewidth=1.2, linestyle=":",
                     label=r"Baseline ($G_{\mathrm{symp}}=0$, $M_{\mathrm{symp}}=1.00$)")

    ax2.scatter([t_hr[p10], t_hr[p16]], [sigma[p10], sigma[p16]], color=COL_OFF, s=28, zorder=5)
    ax2.annotate(
        f"18:00 (10 h): $\\sigma={sigma[p10]:.2f}$, $M={boost[p10]:.3f}$",
        xy=(t_hr[p10], sigma[p10]), xytext=(10.3, 1.50),
        arrowprops=dict(arrowstyle="->", color=COL_OFF, lw=0.8), fontsize=7.9, color="#1E3A8A"
    )
    ax2.annotate(
        f"24:00 (16 h): $\\sigma={sigma[p16]:.2f}$, $M={boost[p16]:.3f}$",
        xy=(t_hr[p16], sigma[p16]), xytext=(16.2, 1.15),
        arrowprops=dict(arrowstyle="->", color=COL_OFF, lw=0.8), fontsize=7.9, color="#1E3A8A"
    )

    ax2.set_xlabel("Time Post-Dose (hours; 0 h = 08:00 local)")
    ax2.set_ylabel(r"Normalized Tone $\sigma(t)$", color=COL_OFF)
    ax2_r.set_ylabel(r"EGP Modifier $M_{\mathrm{symp}}(t)$", color=COL_DM)
    ax2.set_xlim(0, 24)
    ax2.set_xticks(range(0, 25, 2))
    ax2.set_ylim(-0.08, 1.72)
    ax2_r.set_ylim(0.984, 1.344)
    ax2.grid(True)
    ax2.legend([l1, l2, l3], [l1.get_label(), l2.get_label(), l3.get_label()],
               loc="lower left", frameon=True, framealpha=0.94, edgecolor="#E5E7EB")
    ax2.set_title("B. Normalized Sympathetic Tone and Hepatic Glycogenolysis EGP Modifier", loc="left", pad=8, fontsize=9.6)

    fig.tight_layout()
    save_both(fig, "fig1_stimulant_pk_pd")


def make_fig2(data):
    strata_order = [
        ("All Clean Days", "All Clean\n(n=21)"),
        ("Stimulant Days (All)", "Stimulant\n(n=11)"),
        ("Non-Stimulant Days (Active Era)", "Active-Era\nNon-Stim (n=5)"),
        ("All Holdout Days (Out-of-Sample)", "Holdout\n(n=17)"),
    ]
    strata_map = {s["stratum"]: s for s in data["strata"]}

    model_specs = [
        ("MAP Dalla Man 2014", "MAP Dalla Man 2014", COL_DM),
        ("ASID (G_symp = 0)", r"Ext. UVA/Padova ($G_{\mathrm{symp}}=0$)", COL_OFF),
        ("ASID + Stimulant PK", rf"Ext. UVA/Padova + PK ($G_{{\mathrm{{symp}}}}={data['selected_g_symp']:.2f}$)", COL_ON),
        ("ASID + Stimulant PK (EnKF Mean)", "Ext. UVA/Padova + PK (EnKF Mean)", COL_ENKF),
    ]

    fig = plt.figure(figsize=(11.2, 6.8))
    gs = fig.add_gridspec(2, 2, height_ratios=[1.05, 1.0], hspace=0.45, wspace=0.34)
    ax_a = fig.add_subplot(gs[0, 0])
    ax_b = fig.add_subplot(gs[0, 1])
    ax_c = fig.add_subplot(gs[1, 0])
    ax_d = fig.add_subplot(gs[1, 1])

    x = np.arange(len(strata_order)) * 1.35
    w = 0.26

    for mi, (raw_name, label, col) in enumerate(model_specs):
        rmses, biases = [], []
        for s_key, _ in strata_order:
            st = strata_map[s_key]
            m = [mm for mm in st["models"] if mm["model_name"] == raw_name][0]
            rmses.append(m["pooled_rmse"])
            biases.append(m["bias"])
        offset = (mi - 1.5) * w
        bars_a = ax_a.bar(x + offset, rmses, width=w, color=col, alpha=0.92, label=label)
        bars_b = ax_b.bar(x + offset, biases, width=w, color=col, alpha=0.92)
        for bar, val in zip(bars_a, rmses):
            ax_a.text(bar.get_x() + bar.get_width()/2, val + 1.8, f"{val:.0f}",
                      ha="center", va="bottom", fontsize=6.6)
        for bar, val in zip(bars_b, biases):
            va = "bottom" if val >= 0 else "top"
            dy = 2.0 if val >= 0 else -2.5
            ax_b.text(bar.get_x() + bar.get_width()/2, val + dy, f"{val:+.0f}",
                      ha="center", va=va, fontsize=6.6)

    ax_a.set_xticks(x)
    ax_a.set_xticklabels([lbl for _, lbl in strata_order], fontsize=8.0)
    ax_a.set_ylabel("Pooled Evening RMSE (mg/dL)")
    ax_a.set_ylim(0, 130)
    ax_a.grid(True, axis="y")
    ax_a.set_title("A. Evening Withdrawal 6h RMSE by Stratum", loc="left", pad=8)

    ax_b.axhline(0, color="#374151", linewidth=0.9)
    ax_b.set_xticks(x)
    ax_b.set_xticklabels([lbl for _, lbl in strata_order], fontsize=8.0)
    ax_b.set_ylabel("Mean Bias: Pred − Actual (mg/dL)")
    ax_b.set_ylim(-86, 86)
    ax_b.grid(True, axis="y")
    ax_b.set_title("B. Directional Evening Bias by Stratum", loc="left", pad=8)

    handles, labels = ax_a.get_legend_handles_labels()
    fig.legend(handles, labels, loc="upper center", ncol=2, frameon=True,
               framealpha=0.95, edgecolor="#E5E7EB", bbox_to_anchor=(0.5, 1.01))

    # Panel C
    stim_days = [d for d in data["daily_results"] if d["stratum"] == "stimulant"]
    dm_r = [d["dm_rmse"] for d in stim_days]
    off_r = [d["asid_off_rmse"] for d in stim_days]
    on_r = [d["asid_on_rmse"] for d in stim_days]
    dates_short = [d["date"][5:] for d in stim_days]

    xi = np.arange(len(stim_days))
    ax_c.plot(xi, dm_r, marker="o", markersize=4.5, color=COL_DM, lw=1.6, label="MAP Dalla Man 2014")
    ax_c.plot(xi, off_r, marker="s", markersize=4.0, color=COL_OFF, lw=1.5, linestyle="--", label=r"$G_{\mathrm{symp}}=0$")
    ax_c.plot(xi, on_r, marker="^", markersize=4.5, color=COL_ON, lw=1.6, label=rf"$G_{{\mathrm{{symp}}}}={data['selected_g_symp']:.2f}$")
    ax_c.set_xticks(xi)
    ax_c.set_xticklabels(dates_short, rotation=35, ha="right", fontsize=7.6)
    ax_c.set_ylabel("Per-Day 6h RMSE (mg/dL)")
    ax_c.set_ylim(0, 295)
    ax_c.grid(True)
    ax_c.legend(loc="upper left", fontsize=7.3, frameon=True, framealpha=0.92)
    st_stim = strata_map["Stimulant Days (All)"]
    p_dm = st_stim["paired_asid_on_vs_dm"]
    p_off = st_stim["paired_asid_on_vs_off"]
    ax_c.text(
        0.03, 0.65,
        f"vs. DM: Δ={p_dm['mean_delta_rmse']:+.1f} mg/dL (p={p_dm['wilcoxon_p_val_rmse']:.3f})\n"
        f"vs. G=0: Δ={p_off['mean_delta_rmse']:+.2f} mg/dL (p={p_off['wilcoxon_p_val_rmse']:.3f})",
        transform=ax_c.transAxes, fontsize=7.1, va="top",
        bbox=dict(boxstyle="round,pad=0.35", facecolor="#F9FAFB", edgecolor="#D1D5DB", alpha=0.94)
    )
    ax_c.set_title("C. Per-Day 6h RMSE on Stimulant Days (n=11)", loc="left", pad=8)

    # Panel D
    cal_off = [c for c in data["calibrations"] if c["model_name"] == "ASID (G_symp = 0)"][0]
    sweep_g = [0.0] + [r["g_symp"] for r in data["g_symp_sweep"]]
    sweep_obj = [cal_off["train_map_objective"]] + [r["train_map_objective"] for r in data["g_symp_sweep"]]
    sweep_egp = [cal_off["active4"][2]] + [r["active4"][2] for r in data["g_symp_sweep"]]

    ax_d_r = ax_d.twinx()
    ax_d_r.spines["top"].set_visible(False)
    l_obj, = ax_d.plot(sweep_g, sweep_obj, marker="o", color=COL_ON, lw=1.8, label="Train MAP Objective (left)")
    l_egp, = ax_d_r.plot(sweep_g, sweep_egp, marker="s", color=COL_OFF, lw=1.7, linestyle="--", label="Calibrated EGP Multiplier (right)")
    ax_d.axvline(data["selected_g_symp"], color="#6B7280", linestyle=":", lw=1.1)
    ax_d.set_xlabel(r"Sympathetic EGP Gain $G_{\mathrm{symp}}$")
    ax_d.set_ylabel("Train 4D MAP Objective (mg/dL eq.)", color=COL_ON)
    ax_d_r.set_ylabel("Calibrated Baseline EGP Multiplier", color=COL_OFF)
    ax_d.set_ylim(33.85, 34.55)
    ax_d_r.set_ylim(0.99, 1.11)
    ax_d.grid(True)
    ax_d.legend([l_obj, l_egp], [l_obj.get_label(), l_egp.get_label()],
                loc="upper right", fontsize=7.5, frameon=True, framealpha=0.92)
    ax_d.set_title(r"D. Training Identifiability: Baseline EGP vs. $G_{\mathrm{symp}}$", loc="left", pad=8)

    save_both(fig, "fig2_evening_benchmark")


def make_fig3(data):
    target_dates = [
        ("2026-05-22", "A. 2026-05-22 (Train, 20 mg @ 07:15)"),
        ("2026-05-23", "B. 2026-05-23 (Train, 20 mg @ 08:48)"),
        ("2026-05-28", "C. 2026-05-28 (Holdout, 20 mg @ 07:19)"),
    ]
    by_date = {d["date"]: d for d in data["daily_results"]}

    fig, axes = plt.subplots(1, 3, figsize=(11.8, 4.1), sharey=True)
    legend_handles = None

    for idx, (ax, (dt, title)) in enumerate(zip(axes, target_dates)):
        rec = by_date[dt]
        tr = rec["trace"]
        hrs = np.array(tr["local_clock_hr"])
        act = np.array([np.nan if v is None else v for v in tr["actual_bg"]])
        dm = np.array(tr["dm_pred"])
        off = np.array(tr["asid_off_pred"])
        on = np.array(tr["asid_on_pred"])
        p10 = np.array(tr["enkf_on_p10"])
        p90 = np.array(tr["enkf_on_p90"])
        emean = np.array(tr["enkf_on_mean"])

        h1 = ax.axhline(70.0, color=COL_HYPO, linestyle="--", linewidth=1.0, alpha=0.85, label="Hypoglycemia threshold (70 mg/dL)")
        ax.axhspan(35, 70, color="#FEE2E2", alpha=0.35, zorder=0)
        h2 = ax.fill_between(hrs, p10, p90, color=COL_ENKF, alpha=0.18, label="EnKF p10–p90 cone")

        h3, = ax.plot(hrs, dm, color=COL_DM, lw=1.6, linestyle="-.", label="MAP Dalla Man 2014")
        h4, = ax.plot(hrs, off, color=COL_OFF, lw=1.6, linestyle=":", label=r"Ext. UVA/Padova ($G_{\mathrm{symp}}=0$)")
        h5, = ax.plot(hrs, on, color=COL_ON, lw=2.0, label=rf"Ext. UVA/Padova + PK ($G_{{\mathrm{{symp}}}}={data['selected_g_symp']:.2f}$)")
        h6, = ax.plot(hrs, emean, color=COL_ENKF, lw=1.3, linestyle="--", label="EnKF Mean")
        h7, = ax.plot(hrs, act, color=COL_ACTUAL, lw=2.1, label="Actual CGM")

        if legend_handles is None:
            legend_handles = [h7, h3, h4, h5, h6, h2, h1]

        box_positions = [
            (0.03, 0.97, "left", "top"),   # Panel A: clear of 23:30-24:00 CGM peak
            (0.97, 0.97, "right", "top"),  # Panel B: upper right corner open
            (0.03, 0.97, "left", "top"),   # Panel C: clear of right-side DM & EnKF peaks
        ]
        bx, by, bha, bva = box_positions[idx]
        ax.text(
            bx, by,
            f"Actual min: {rec['actual_min_bg']:.0f} mg/dL\n"
            f"DM RMSE: {rec['dm_rmse']:.1f}\n"
            f"G=0 RMSE: {rec['asid_off_rmse']:.1f}\n"
            f"PK RMSE: {rec['asid_on_rmse']:.1f}\n"
            f"EnKF p10 min: {rec['enkf_on_p10_min_bg']:.0f}",
            transform=ax.transAxes, ha=bha, va=bva, fontsize=7.2,
            bbox=dict(boxstyle="round,pad=0.35", facecolor="white", edgecolor="#D1D5DB", alpha=0.92)
        )

        ax.set_title(title, loc="left", fontsize=9.2, pad=7)
        ax.set_xlabel("Local Time (CDT)")
        ax.set_xticks([18, 19, 20, 21, 22, 23, 24])
        ax.set_xticklabels(["18:00", "19:00", "20:00", "21:00", "22:00", "23:00", "24:00"], rotation=25, fontsize=7.8)
        ax.set_xlim(18.0, 24.0)
        ax.set_ylim(35, 315)
        ax.grid(True)

    axes[0].set_ylabel("Glucose Concentration (mg/dL)")
    fig.legend(handles=legend_handles, loc="upper center", ncol=4, frameon=True,
               framealpha=0.95, edgecolor="#E5E7EB", bbox_to_anchor=(0.5, 1.08))
    fig.subplots_adjust(wspace=0.12, top=0.82)
    save_both(fig, "fig3_evening_trajectories")


def main():
    with open(JSON_PATH) as f:
        data = json.load(f)
    make_fig1(data)
    make_fig2(data)
    make_fig3(data)


if __name__ == "__main__":
    main()
