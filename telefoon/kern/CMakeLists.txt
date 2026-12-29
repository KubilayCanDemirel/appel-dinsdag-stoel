cmake_minimum_required(VERSION 3.21)
project(telefoonkern C CXX)
set(CMAKE_CXX_STANDARD 17)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
set(LLAMA_DIR "" CACHE PATH "map met de broncode van llama.cpp")

set(BUILD_SHARED_LIBS OFF CACHE BOOL "" FORCE)
foreach(o LLAMA_BUILD_COMMON LLAMA_BUILD_TOOLS LLAMA_BUILD_SERVER)
    set(${o} ON CACHE BOOL "" FORCE)
endforeach()
foreach(o LLAMA_BUILD_APP LLAMA_BUILD_EXAMPLES LLAMA_BUILD_TESTS LLAMA_BUILD_UI LLAMA_USE_PREBUILT_UI LLAMA_OPENSSL MTMD_VIDEO GGML_OPENMP)
    set(${o} OFF CACHE BOOL "" FORCE)
endforeach()
set(CMAKE_MACOSX_BUNDLE OFF)   # iOS maakt van elk hulpprogramma een app-bundel, en daar loopt llama.cpp op vast
add_subdirectory(${LLAMA_DIR} llama EXCLUDE_FROM_ALL)

add_library(telefoonkern STATIC telefoon.cpp telefoon.h)
target_include_directories(telefoonkern PUBLIC ${CMAKE_CURRENT_SOURCE_DIR} PRIVATE ${LLAMA_DIR}/vendor ${LLAMA_DIR}/vendor/hash)
target_link_libraries(telefoonkern PUBLIC llama-server-impl vendor::hash)

if (NOT CMAKE_SYSTEM_NAME STREQUAL "iOS")
    add_executable(kern-test test.cpp)   # draait de kern op een gewone computer, met nepbeeld
    target_link_libraries(kern-test PRIVATE telefoonkern)
endif()
