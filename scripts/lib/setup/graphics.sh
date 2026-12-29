#!/usr/bin/env bash
# Optional graphics card for photo indexing, part of step 9.
set -euo pipefail

configure_graphics() {
    local nodes=/dev/dri drm=/sys/class/drm
    local previous device group node name vendor mode gid default=n i
    local -a choices=()
    local -A groups=() brands=()
    previous="$(env_get SKADIA_ML_GPU_DEVICE)"
    if [ -n "$previous" ] && ! ascii_matches "$previous" '^/dev/dri/renderD[0-9]+$'; then
        error "SKADIA_ML_GPU_DEVICE must be empty or a render device such as /dev/dri/renderD128."
        exit 1
    fi
    if [ "$OS" = Linux ] && ! "$WSL" && { "$ML_ENABLED" || [ -n "$previous" ]; }; then
        for node in "$nodes"/renderD*; do
            name="${node##*/}"
            [[ -c "$node" && ! -L "$node" && "$name" =~ ^renderD[0-9]+$ ]] || continue
            read -r vendor 2>/dev/null < "$drm/$name/device/vendor" || continue
            case "$vendor" in
                0x1002) vendor=AMD ;;
                0x8086) vendor=Intel ;;
                *) continue ;;
            esac
            read -r mode gid < <(stat -c '%a %g' "$node" 2>/dev/null) || continue
            device="/dev/dri/$name"
            group=""
            if [[ "$mode" != *[67] ]]; then
                if [[ "$mode" != *[67]? || ! "$gid" =~ ^[0-9]+$ ]]; then
                    continue
                fi
                if [ "$RUNTIME" = podman ] && [ "$SKADIA_SELECTED_ML_USERNS_MODE" = keep-id ]; then
                    if "$ML_ENABLED" || [ "$previous" = "$device" ]; then
                        warn "$device needs group access. Rootless Podman cannot pass that group through Compose. Photo indexing will use the CPU unless another card is selected."
                    fi
                    continue
                fi
                group="$gid"
            fi
            choices+=("$device")
            groups[$device]="$group"
            brands[$device]="$vendor"
        done
    fi

    if [ "$RUNTIME" = docker ] && [ "${#choices[@]}" -gt 0 ]; then
        local system
        if ! system="$(docker info --format '{{.OperatingSystem}} {{.SecurityOptions}}' 2>/dev/null)"; then
            # An offline daemon says nothing about a saved device. Keep it
            # if present, but do not offer cards until the host is known.
            warn "Cannot check the Docker host. Skipping graphics card selection."
            choices=()
        elif [[ "${system,,}" == *"docker desktop"* ]]; then
            choices=()
            brands=()
        elif [[ "$system" == *name=rootless* ]]; then
            for i in "${!choices[@]}"; do
                device="${choices[$i]}"
                [ -n "${groups[$device]}" ] || continue
                if "$ML_ENABLED" || [ "$previous" = "$device" ]; then
                    warn "$device needs group access. Rootless Docker cannot pass that group to the container. Photo indexing will use the CPU unless another card is selected."
                fi
                unset "choices[$i]" "brands[$device]"
            done
            choices=("${choices[@]}")
        fi
    fi

    device="$previous"
    if [ -n "$previous" ] && [ -z "${brands[$previous]:-}" ]; then
        warn "The selected graphics card is missing or unsupported here. Switching photo indexing to the CPU."
        device=""
    fi
    if "$ML_ENABLED" && ! "$QUIET" && [ "${#choices[@]}" -gt 0 ]; then
        # shellcheck disable=SC2154  # set by env_file.sh
        if [ -n "$device" ] || { [ -z "$previous" ] && "$_new_install"; } || "$_env_created_now"; then
            default=y
        fi
        echo "Photo indexing can use a graphics card. Searches and retries run on the CPU."
        for i in "${!choices[@]}"; do
            echo "  $((i + 1))) ${brands[${choices[$i]}]} ${choices[$i]}"
        done
        ask_yes_no "Use a graphics card for photo indexing?" "$default"
        if [ "$ANSWER" = n ]; then
            device=""
        elif [ "${#choices[@]}" -eq 1 ]; then
            device="${choices[0]}"
        else
            ask_choice "Graphics card" "$device" "${choices[@]}"
            device="$ANSWER"
        fi
    fi

    group=""
    if [ -n "$device" ]; then
        group="${groups[$device]}"
        if [ -n "$group" ]; then
            info "Adding device group $group to the ML container for $device."
        fi
    fi
    env_set SKADIA_ML_GPU_DEVICE "$device"
    env_set SKADIA_ML_GPU_GROUP "$group"
}

configure_graphics
