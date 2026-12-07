#!/usr/bin/env python3
"""Apply a narrow research patch to the pinned ClickHouse checkout, not ModHouse.
No persistence or server behavior changes intended; never ship this build.
"""
from pathlib import Path
import sys
root = Path(sys.argv[1])
def edit(path, old, new):
    p=root/path
    text=p.read_text()
    if text.count(old)!=1:
        raise RuntimeError(f"{path}: expected one match for {old[:100]!r}, got {text.count(old)}")
    p.write_text(text.replace(old,new,1))
edit("src/Parsers/IParser.h","    bool enable_highlighting = false;",
     "    const char * source_range_begin = nullptr; // research, opt-in\n    bool enable_highlighting = false;")
edit("src/Parsers/IAST.h","    virtual ~IAST();",
     "    // Research: offsets relative to the original parse buffer; never persisted.\n    std::pair<UInt32, UInt32> source_range{};\n    virtual ~IAST();")
edit("src/Parsers/IParserBase.cpp","#include <Parsers/IParserBase.h>",
     "#include <Parsers/IParserBase.h>\n#include <Parsers/IAST.h>")
edit("src/Parsers/IParserBase.cpp","            Highlight type = highlight();",
     """            if (expected.source_range_begin && node && pos->begin > begin)
            {
                Pos prev = pos;
                --prev;
                node->source_range = {static_cast<UInt32>(begin - expected.source_range_begin),
                    static_cast<UInt32>(prev->end - expected.source_range_begin)};
            }
            Highlight type = highlight();""")
edit("src/Parsers/ASTSetQuery.h","    SettingsChanges changes;",
     "    SettingsChanges changes;\n    std::vector<std::pair<UInt32, UInt32>> source_value_ranges;")
edit("src/Parsers/ParserSetQuery.h","                                                         bool enable_shorthand_syntax);",
     "                                                         bool enable_shorthand_syntax,\n                                                         std::pair<UInt32, UInt32> * source_value_range = nullptr);")
edit("src/Parsers/ParserSetQuery.cpp","Parameter & parameter, IParser::Pos & pos, Expected & expected, bool enable_shorthand_syntax)",
     "Parameter & parameter, IParser::Pos & pos, Expected & expected, bool enable_shorthand_syntax, std::pair<UInt32, UInt32> * source_value_range)")
# Capture the value boundaries before the temporary literal AST is discarded.
p=root/"src/Parsers/ParserSetQuery.cpp"
s=p.read_text()
start=s.index("bool ParserSetQuery::parseNameValuePairWithParameterOrDefault(")
end=s.index("bool ParserSetQuery::parseImpl(",start)
part=s[start:end]
anchor="    have_eq = s_eq.ignore(pos, expected);"
assert part.count(anchor)==1
part=part.replace(anchor,anchor+"""
    const char * value_begin = pos->begin;
    auto record_value_range = [&]
    {
        if (source_value_range && expected.source_range_begin && have_eq && pos->begin > value_begin)
        {
            auto prev = pos;
            --prev;
            *source_value_range = {static_cast<UInt32>(value_begin - expected.source_range_begin),
                static_cast<UInt32>(prev->end - expected.source_range_begin)};
        }
    };
""")
for anchor in ["                change.value = createFieldFromAST(function_ast);","                change.value = createFieldFromAST(substitution);","    change.shorthand = !have_eq;"]:
    assert part.count(anchor)==1
    part=part.replace(anchor,anchor+"\n"+("    " if anchor.startswith("    change") else "                ")+"record_value_range();")
p.write_text(s[:start]+part+s[end:])
edit("src/Parsers/ParserSetQuery.cpp","    SettingsChanges changes;\n    NameToNameVector query_parameters;",
     "    SettingsChanges changes;\n    std::vector<std::pair<UInt32, UInt32>> source_value_ranges;\n    NameToNameVector query_parameters;")
edit("src/Parsers/ParserSetQuery.cpp","        if (!parseNameValuePairWithParameterOrDefault(setting, name_of_default_setting, parameter, pos, expected, shorthand_syntax))",
     "        std::pair<UInt32, UInt32> source_value_range{};\n        if (!parseNameValuePairWithParameterOrDefault(setting, name_of_default_setting, parameter, pos, expected, shorthand_syntax, &source_value_range))")
edit("src/Parsers/ParserSetQuery.cpp","        else\n            changes.push_back(std::move(setting));",
     """        else
        {
            changes.push_back(std::move(setting));
            if (expected.source_range_begin)
                source_value_ranges.push_back(source_value_range);
        }""")
edit("src/Parsers/ParserSetQuery.cpp","    query->changes = std::move(changes);",
     "    query->changes = std::move(changes);\n    query->source_value_ranges = std::move(source_value_ranges);")
edit("utils/wasm-parser/wasm_parser.cpp","#include <Parsers/IAST.h>",
     """#include <Parsers/IAST.h>
#include <Parsers/ASTCreateQuery.h>
#include <Parsers/ASTAlterQuery.h>
#include <Parsers/ASTExpressionList.h>
#include <Parsers/ASTSetQuery.h>
#include <Parsers/ASTDictionary.h>
#include <Parsers/ASTFunction.h>
#include <Parsers/ASTLiteral.h>""")
edit("utils/wasm-parser/wasm_parser.cpp","    diagnostics.expected.enable_highlighting = true;",
     "    diagnostics.expected.enable_highlighting = true;\n    diagnostics.expected.source_range_begin = query;")
# Sidecar keyed by structural address and ALTER command index, not SQL text.
# No traversal of dead nodes or dereferencing saved pointers.
edit("utils/wasm-parser/wasm_parser.cpp","    writeHighlights(diagnostics, query, out);",
     r'''    out << "\"source_ranges\":[";
    bool first_range = true;
    auto emit = [&](std::string address, int command, std::pair<UInt32, UInt32> range)
    {
        if (range.first >= range.second || range.second > size)
            return;
        if (!first_range) out << ',';
        first_range = false;
        out << "{\"address\":";
        writeJSONText(address, out);
        out << ",\"command\":" << command << ",\"begin\":" << range.first
            << ",\"end\":" << range.second << '}';
    };
    auto emit_settings = [&](const DB::ASTSetQuery * settings, int command)
    {
        if (!settings || settings->source_value_ranges.size() != settings->changes.size())
            return;
        for (size_t i = 0; i < settings->changes.size(); ++i)
            emit("setting." + settings->changes[i].name, command, settings->source_value_ranges[i]);
    };
    if (parsed == 1 && ast)
    {
        if (const auto * create = ast->as<DB::ASTCreateQuery>())
        {
            if (create->storage)
            {
                emit_settings(create->storage->settings, -1);
                if (create->storage->ttl_table)
                    emit("ttl", -1, create->storage->ttl_table->source_range);
                const auto * engine = create->storage->engine;
                if (engine && engine->arguments)
                {
                    size_t index = 0;
                    for (const auto & arg : engine->arguments->children)
                    {
                        if (arg->as<DB::ASTLiteral>())
                            emit("engine." + std::to_string(index), -1, arg->source_range);
                        ++index;
                    }
                }
            }
            if (create->dictionary && create->dictionary->source && create->dictionary->source->elements)
            {
                for (const auto & element : create->dictionary->source->elements->children)
                    if (const auto * pair = element->as<DB::ASTPair>(); pair && pair->second && pair->second->as<DB::ASTLiteral>())
                        emit("source." + pair->first, -1, pair->second->source_range);
            }
        }
        if (const auto * alter = ast->as<DB::ASTAlterQuery>(); alter && alter->command_list)
        {
            int index = 0;
            for (const auto & child : alter->command_list->children)
            {
                if (const auto * command = child->as<DB::ASTAlterCommand>())
                {
                    if (command->settings_changes)
                        emit_settings(command->settings_changes->as<DB::ASTSetQuery>(), index);
                    if (command->type == DB::ASTAlterCommand::MODIFY_TTL && command->ttl)
                        emit("ttl", index, command->ttl->source_range);
                }
                ++index;
            }
        }
    }
    out << "],";
    writeHighlights(diagnostics, query, out);''')
print("Research patch applied. All anchors matched exactly.")
