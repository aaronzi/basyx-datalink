# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT


def sweep(point, duration):
    low = high = None
    for rate in [10, 50, 100, 500, 1000, 5000]:
        valid, delivery = point("hot", rate, duration, 256, 1)
        if not valid:
            high = high or rate
            break
        if delivery == 1 and high is None:
            low = rate
        elif delivery < 1 and high is None:
            high = rate
        if delivery < 0.9:
            break
    if low and high:
        for _ in range(3):
            mid = (low + high) // 2
            if mid == low:
                break
            valid, delivery = point("hot", mid, duration, 256, 1)
            if not valid:
                high = mid
                continue
            if delivery == 1:
                low = mid
            else:
                high = mid
        if high < 5000:
            point("hot", high, duration, 256, 2)
        point("hot", low, duration, 256, 2)
    elif low:
        point("hot", low, duration, 256, 2)
